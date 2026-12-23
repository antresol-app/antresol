// Package audioml is the server's side of the audio models: it finds the
// helper executable (cmd/antresol-audioml), runs it like ffmpeg (low
// priority, held with SIGSTOP while the server is busy, killed with its
// context) and keeps the model files, which are downloaded only when asked.
//
// The models run in a process of their own so that their memory is apart
// from the server's and a crash or the OOM killer takes only them; the
// server stays CGO_ENABLED=0 and works unchanged without the helper.
package audioml

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// HelperName is the helper executable's file name.
const HelperName = "antresol-audioml"

const (
	// SpeechRate is the sample rate of Speech's input and output.
	SpeechRate = 48000
	// SpeechHop: Speech hears the audio in overlapping pieces that begin
	// every SpeechHop samples and carries nothing from one to the next but
	// their cross-fade. So a run over the audio from a multiple of it on
	// gives, from its second hop on, the very samples a run from the start
	// gives there.
	SpeechHop = 7 * SpeechRate
	// LanguageRate is the sample rate of Languages' excerpts.
	LanguageRate = 16000
	// MaxExcerpt is the longest excerpt the language model hears; the rest
	// of a longer one is cut off.
	MaxExcerpt = 30 * LanguageRate
)

// The helper's exit statuses (its side of the errors below).
const (
	ExitUsage   = 2
	ExitRuntime = 3
	ExitModel   = 4
	ExitInput   = 5
)

var (
	// ErrNoHelper: the helper executable is not installed.
	ErrNoHelper = errors.New("audioml: helper not found")
	// ErrNoRuntime: the helper cannot load the ONNX Runtime library.
	ErrNoRuntime = errors.New("audioml: ONNX Runtime library not available")
	// ErrBadModel: a model file is missing or the runtime refuses it.
	ErrBadModel = errors.New("audioml: model not usable")
	// ErrBadInput: the audio is not what the mode reads.
	ErrBadInput = errors.New("audioml: bad input audio")
	// ErrKilled: the helper was killed by a signal nobody here sent (the
	// kernel's OOM killer): do not retry the same way.
	ErrKilled = errors.New("audioml: helper killed (out of memory?)")
	// ErrTimeLimit: the helper ran (not held) longer than Options.Limit.
	ErrTimeLimit = errors.New("audioml: helper ran past its time limit")
)

// HelperError is any other failure of a helper run.
type HelperError struct {
	Err    error
	Stderr string // the end of what the helper said
}

func (e *HelperError) Error() string {
	if e.Stderr == "" {
		return "audioml: helper: " + e.Err.Error()
	}
	return "audioml: helper: " + e.Err.Error() + ": " + e.Stderr
}

func (e *HelperError) Unwrap() error { return e.Err }

// Helper is an installed helper.
type Helper struct {
	// Path is the executable.
	Path string
	// Library is the ONNX Runtime shared library; "": the helper's own
	// search (VAULT_ONNXRUNTIME, ../lib/antresol beside it, the system's).
	Library string
}

// Find returns the helper: path when given, else $VAULT_AUDIOML, else the
// one beside the server's executable, else the one in PATH. ErrNoHelper
// when there is none. It does not run it; Check does.
func Find(path string) (*Helper, error) {
	if path == "" {
		path = os.Getenv("VAULT_AUDIOML")
	}
	if path == "" {
		if exe, err := os.Executable(); err == nil {
			beside := filepath.Join(filepath.Dir(exe), HelperName)
			if st, err := os.Stat(beside); err == nil && !st.IsDir() {
				path = beside
			}
		}
	}
	if path == "" {
		path = HelperName
	}
	p, err := exec.LookPath(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoHelper, err)
	}
	return &Helper{Path: p}, nil
}

// Options of one helper run.
type Options struct {
	// Threads of the model's computation; 0: DefaultThreads().
	Threads int
	// OneThread keeps the whole helper on one thread (the server's
	// one-thread mode for background work); it overrides Threads.
	OneThread bool
	// Busy, when it says true, holds the helper stopped (SIGSTOP) until it
	// says false again. nil: never.
	Busy func() bool
	// Limit kills the helper once it has run, not counting the time held,
	// longer than this. 0: no limit.
	Limit time.Duration
}

// DefaultThreads is 4, or the machine's CPUs when it has fewer.
func DefaultThreads() int { return min(4, runtime.NumCPU()) }

func (o Options) threads() int {
	switch {
	case o.OneThread:
		return 1
	case o.Threads > 0:
		return o.Threads
	}
	return DefaultThreads()
}

// yieldEvery is how often Busy is asked.
var yieldEvery = 250 * time.Millisecond

// run runs one mode of the helper over stdin (nil: none) and stdout, and
// returns once the helper has ended and, when it succeeded, stdout has taken
// all it wrote. It does not wait for a Read of stdin or a Write of stdout
// that does not return (see pump).
func (h *Helper) run(ctx context.Context, o Options, stdin io.Reader, stdout io.Writer, mode string, args ...string) (moved, error) {
	all := []string{mode, "--threads", strconv.Itoa(o.threads())}
	if h.Library != "" {
		all = append(all, "--lib", h.Library)
	}
	cmd := exec.CommandContext(ctx, h.Path, append(all, args...)...)
	cmd.SysProcAttr = sysProcAttr()
	stderr := &tail{max: 4 << 10}
	cmd.Stderr = stderr
	cmd.WaitDelay = 10 * time.Second // for stderr alone

	// The pipes are ours, not exec's: Wait would wait for its copying
	// goroutines however long they sit in the caller's Read or Write, and
	// its WaitDelay would cut a slow consumer's last output off.
	outR, outW, err := os.Pipe()
	if err != nil {
		return moved{}, err
	}
	cmd.Stdout = outW
	var inR, inW *os.File
	if stdin != nil {
		if inR, inW, err = os.Pipe(); err != nil {
			outR.Close()
			outW.Close()
			return moved{}, err
		}
		cmd.Stdin = inR
	}
	out := newPump(outR)
	go out.drain(stdout, outR)
	var in *pump
	if stdin != nil {
		in = newPump(inW)
		go in.feed(inW, stdin)
	}

	media.LowPriority(cmd)
	busy := o.Busy
	if busy == nil {
		busy = func() bool { return false }
	}
	// Pdeathsig follows the thread that started the child: keep this one.
	runtime.LockOSThread()
	err = media.RunYieldingLimit(cmd, busy, yieldEvery, o.Limit)
	runtime.UnlockOSThread()

	// the helper is gone: without our copies of its ends, stdin's writer
	// gets EPIPE and stdout's reader the end of what it wrote
	outW.Close()
	if inR != nil {
		inR.Close()
	}
	if err == nil {
		select {
		case <-out.done: // however slowly stdout takes it
		case <-ctx.Done():
		}
	}
	var m moved
	m.out, _, m.outErr = out.stop()
	if in != nil {
		m.in, m.inEnded, m.inErr = in.stop()
	}

	switch {
	case ctx.Err() != nil:
		return m, ctx.Err()
	case err == nil:
		return m, nil
	case errors.Is(err, media.ErrPastLimit):
		return m, ErrTimeLimit
	case media.KilledBySignal(err):
		return m, ErrKilled
	}
	said := strings.TrimSpace(stderr.String())
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		for code, kind := range map[int]error{ExitRuntime: ErrNoRuntime, ExitModel: ErrBadModel, ExitInput: ErrBadInput} {
			if ee.ExitCode() == code {
				return m, fmt.Errorf("%w: %s", kind, said)
			}
		}
	}
	return m, &HelperError{Err: err, Stderr: said}
}

// moved is what went through a run's pipes.
type moved struct {
	in, out       int64 // bytes read from stdin, taken by stdout
	inErr, outErr error // the caller's Read's and Write's
	inEnded       bool  // stdin was read to its end
}

// pump copies between the caller's reader or writer and one of our pipe
// ends. A call into the caller's code may never return, so stop does not
// wait for one in progress; after stop no other one starts.
type pump struct {
	pipe io.Closer
	done chan struct{}

	mu              sync.Mutex
	stopped, inCall bool
	ended           bool
	n               int64
	err             error
}

func newPump(pipe io.Closer) *pump { return &pump{pipe: pipe, done: make(chan struct{})} }

// call makes one call into the caller's code; false: stopped, not made.
func (p *pump) call(f func() (int, error)) (n int, err error, ok bool) {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return 0, nil, false
	}
	p.inCall = true
	p.mu.Unlock()

	n, err = f()

	p.mu.Lock()
	defer p.mu.Unlock()
	p.inCall = false
	p.n += int64(n)
	switch {
	case err == io.EOF:
		p.ended = true
	case err != nil:
		p.err = err
	}
	return n, err, true
}

// feed writes r into the helper's stdin w and closes it.
func (p *pump) feed(w io.WriteCloser, r io.Reader) {
	defer close(p.done)
	defer w.Close()
	buf := make([]byte, 64<<10)
	for {
		n, err, ok := p.call(func() (int, error) { return r.Read(buf) })
		if !ok {
			return
		}
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return // the helper is gone; its exit says why
			}
		}
		if err != nil {
			return
		}
	}
}

// drain writes the helper's stdout r to w. It closes r when it ends, so a
// failed w stops the helper.
func (p *pump) drain(w io.Writer, r io.ReadCloser) {
	defer close(p.done)
	defer r.Close()
	buf := make([]byte, 64<<10)
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			_, err, ok := p.call(func() (int, error) {
				wrote, err := w.Write(buf[:n])
				if err == nil && wrote < n {
					err = io.ErrShortWrite
				}
				return wrote, err
			})
			if !ok || err != nil {
				return
			}
		}
		if rerr != nil {
			return
		}
	}
}

// stop ends the pump and reports what it moved.
func (p *pump) stop() (n int64, ended bool, err error) {
	p.mu.Lock()
	p.stopped = true
	inCall := p.inCall
	p.mu.Unlock()
	p.pipe.Close() // ends a read or write of the pipe itself
	if !inCall {
		<-p.done
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n, p.ended, p.err
}

// Check runs the helper far enough to load the runtime library.
func (h *Helper) Check(ctx context.Context) error {
	_, err := h.run(ctx, Options{OneThread: true, Limit: time.Minute}, nil, io.Discard, "check")
	return err
}

// Speech extracts the speech of a mono track: in is raw float32
// little-endian PCM at SpeechRate, out receives the same number of samples
// of the speech alone, sample-aligned. It streams in bounded memory: out is
// written while in is read, about 8 s behind.
//
// It returns when out has taken everything, however slowly, or when the run
// fails: ctx ends, Options.Limit is passed, the helper dies, in or out
// fails. A Read of in or a Write of out that is blocked then is not waited
// for: it may still be running when Speech has returned (close the source or
// destination to end it), and no other one starts. On an error out holds
// only a part.
func (h *Helper) Speech(ctx context.Context, model string, in io.Reader, out io.Writer, o Options) error {
	m, err := h.run(ctx, o, in, out, "speech", "--model", model)
	// a failing destination or source (a full disk) is the cause, not the
	// helper's death of the broken pipe that follows
	if ctx.Err() == nil {
		if m.outErr != nil {
			return fmt.Errorf("audioml: writing the speech: %w", m.outErr)
		}
		if m.inErr != nil {
			return fmt.Errorf("audioml: reading the audio: %w", m.inErr)
		}
	}
	if err != nil {
		return err
	}
	if !m.inEnded || m.in != m.out {
		return &HelperError{Err: fmt.Errorf("%d bytes of speech for %d of input", m.out, m.in)}
	}
	return nil
}

// tail keeps the last max bytes written to it.
type tail struct {
	max int
	buf bytes.Buffer
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf.Write(p)
	if over := t.buf.Len() - t.max; over > 0 {
		t.buf.Next(over)
	}
	return len(p), nil
}

func (t *tail) String() string { return t.buf.String() }
