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
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// HelperName is the helper executable's file name.
const HelperName = "antresol-audioml"

const (
	// SpeechRate is the sample rate of Speech's input and output.
	SpeechRate = 48000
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

// run runs one mode of the helper over stdin and stdout.
func (h *Helper) run(ctx context.Context, o Options, stdin io.Reader, stdout io.Writer, mode string, args ...string) error {
	all := []string{mode, "--threads", strconv.Itoa(o.threads())}
	if h.Library != "" {
		all = append(all, "--lib", h.Library)
	}
	cmd := exec.CommandContext(ctx, h.Path, append(all, args...)...)
	cmd.SysProcAttr = sysProcAttr()
	stderr := &tail{max: 4 << 10}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	// a reader that never returns must not hold Wait after the helper is gone
	cmd.WaitDelay = 10 * time.Second
	media.LowPriority(cmd)
	busy := o.Busy
	if busy == nil {
		busy = func() bool { return false }
	}
	// Pdeathsig follows the thread that started the child: keep this one.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := media.RunYieldingLimit(cmd, busy, yieldEvery, o.Limit)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err == nil:
		return nil
	case errors.Is(err, media.ErrPastLimit):
		return ErrTimeLimit
	case media.KilledBySignal(err):
		return ErrKilled
	}
	said := strings.TrimSpace(stderr.String())
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		for code, kind := range map[int]error{ExitRuntime: ErrNoRuntime, ExitModel: ErrBadModel, ExitInput: ErrBadInput} {
			if ee.ExitCode() == code {
				return fmt.Errorf("%w: %s", kind, said)
			}
		}
	}
	return &HelperError{Err: err, Stderr: said}
}

// Check runs the helper far enough to load the runtime library.
func (h *Helper) Check(ctx context.Context) error {
	return h.run(ctx, Options{OneThread: true, Limit: time.Minute}, nil, io.Discard, "check")
}

// Speech extracts the speech of a mono track: in is raw float32
// little-endian PCM at SpeechRate, out receives the same number of samples
// of the speech alone, sample-aligned. It streams in bounded memory: out is
// written while in is read, about 8 s behind.
//
// On an error out holds only a part. When ctx ends while in blocks, Speech
// returns after 10 s and the goroutine reading in may still be in its Read:
// close the source then.
func (h *Helper) Speech(ctx context.Context, model string, in io.Reader, out io.Writer, o Options) error {
	cr, cw := &countReader{r: in}, &countWriter{w: out}
	err := h.run(ctx, o, cr, cw, "speech", "--model", model)
	// a failing destination or source (a full disk) is the cause, not the
	// helper's death of the broken pipe that follows
	if ctx.Err() == nil {
		if cw.err != nil {
			return fmt.Errorf("audioml: writing the speech: %w", cw.err)
		}
		if cr.err != nil {
			return fmt.Errorf("audioml: reading the audio: %w", cr.err)
		}
	}
	if err != nil {
		return err
	}
	if cr.n != cw.n {
		return &HelperError{Err: fmt.Errorf("%d bytes of speech for %d of input", cw.n, cr.n)}
	}
	return nil
}

type countReader struct {
	r   io.Reader
	n   int64
	err error // the first, but for the end
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && err != io.EOF && c.err == nil {
		c.err = err
	}
	return n, err
}

type countWriter struct {
	w   io.Writer
	n   int64
	err error // the first
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if err != nil && c.err == nil {
		c.err = err
	}
	return n, err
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
