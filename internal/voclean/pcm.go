package voclean

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

const (
	// rate: every track is decoded and processed at 48 kHz.
	rate = 48000
	// formatWhitelist: the containers a library video can be (a file named
	// .mkv could be anything else).
	formatWhitelist = "matroska,webm,mov,mp4,m4a,3gp,3g2,mj2,avi,mpegts"
	// timeline fills a gap in a decoded stream's timestamps with silence
	// (and drops an overlap), so its samples stay on its own timestamps.
	// Only hard compensation (silence in, samples out past 5 ms); no
	// stretching. Where the stream starts on the file's timeline is the
	// lead's (probeLeads): not aresample's first_pts=0, which a filter graph
	// built anew mid-stream (ffmpeg does that when the frames change format
	// or layout, as the last frame of many DTS tracks does) took as a new
	// start, padding the stream's whole length of silence there at once —
	// gigabytes of memory, and a silent tail as long as the film.
	timeline = "aresample=min_comp=0.001:min_hard_comp=0.005"
	// readFrames: frames per block handed from a pipe to the DSP.
	readFrames = 4096
	// pipeBlocks: blocks buffered per stream, so the streams' interleaving
	// in the file (well under a second) never stalls ffmpeg while the DSP
	// waits on another stream.
	pipeBlocks = 48
	yieldEvery = 250 * time.Millisecond
)

// stallAfter: a read that hands the DSP no block for this long of running
// (not held) time is ended: ErrBadlyInterleaved when the lockstep read
// waits on an empty stream while another's queue is full (the file's
// streams are interleaved too coarsely for the queues: a verdict on the
// file), else ErrStalled (the disk starved at idle I/O priority, a slow
// encoder, a hung ffmpeg: a failure, retried).
var stallAfter = 60 * time.Second

var (
	// ErrBadlyInterleaved: the file's streams could not be read in step.
	ErrBadlyInterleaved = errors.New("badly interleaved: the streams cannot be read in step")
	// ErrStalled: the read made no progress, for no reason of the file's.
	ErrStalled = errors.New("read stalled: no progress")
	// ErrDecoderMemory: the decoding ffmpeg grew past Input.MaxRSS, or was
	// killed by a signal nobody here sent (the kernel's OOM killer): not
	// retried the same way.
	ErrDecoderMemory = errors.New("decoder memory over its limit")
)

// source is a stream to decode: its input (0: the file, k: its external
// track k-1, Input.External), its index in the file and channel count.
type source struct{ input, idx, ch int }

// decoder is one ffmpeg reading the file once and decoding several audio
// streams, each as interleaved f32le PCM on its own pipe (fd 3, 4, …).
type decoder struct {
	cmd     *exec.Cmd
	outs    []*pcmStream
	readers []*os.File
	stderr  *tailBuffer
	quit    chan struct{}
	exited  chan struct{}
	werr    error
	once    sync.Once
	// taken counts the blocks handed to the DSP (the stall watchdog's
	// sign of progress); stall closes when it gives up
	taken     atomic.Int64
	stall     chan struct{}
	stallOnce sync.Once
	// waiting: the stream the DSP waits on for a block (-1: none);
	// interleaved: the stall was the file's interleaving
	waiting     atomic.Int32
	interleaved atomic.Bool
	// killed: this side killed ffmpeg (a stall, the time limit, an abort,
	// the memory limit); overMemory: for the memory limit
	killed     atomic.Bool
	overMemory atomic.Bool
	maxRSS     int64
}

// pcmStream is one decoded stream, read by its own goroutine into a
// bounded queue of blocks.
type pcmStream struct {
	ch int
	// lead: frames of silence before the stream's first (positive), or of
	// its first frames dropped (negative): where it starts on the read's
	// timeline (probeLeads)
	lead   int
	blocks chan []float32
	cur    []float32
	err    error // set before blocks closes
}

// startDecoder decodes srcs of in from startMs for durMs (0: to the end),
// at the lowest priority, reading only a local file of a video container.
// in.Busy (nil: never) holds ffmpeg stopped while it says so; it is killed
// once it has run longer than in.Limit (0: none). With in.OneThread it
// uses one thread (media.SingleThread, which limits the last output; the
// others are plain PCM).
func startDecoder(ctx context.Context, ffmpeg string, in Input, srcs []source, startMs, durMs int64) (*decoder, error) {
	leads, err := probeLeads(ctx, ffmpeg, in, srcs, startMs, durMs)
	if err != nil {
		return nil, err
	}
	args := inputArgs(in, startMs, durMs)
	var readers, writers []*os.File
	closeAll := func() {
		for _, f := range append(readers, writers...) {
			f.Close()
		}
	}
	for k, s := range srcs {
		r, w, err := os.Pipe()
		if err != nil {
			closeAll()
			return nil, err
		}
		readers, writers = append(readers, r), append(writers, w)
		args = append(args, "-map", mapArg(s), "-vn", "-sn", "-dn", "-af", timeline,
			"-f", "f32le", "-ac", strconv.Itoa(s.ch), "-ar", strconv.Itoa(rate), "pipe:"+strconv.Itoa(3+k))
	}
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	d := &decoder{cmd: cmd, stderr: &tailBuffer{max: 8 << 10}, quit: make(chan struct{}), exited: make(chan struct{}),
		stall: make(chan struct{}), readers: readers, maxRSS: in.MaxRSS}
	d.waiting.Store(-1)
	cmd.Stderr = d.stderr
	cmd.ExtraFiles = writers
	media.LowPriority(cmd)
	if in.OneThread {
		media.SingleThread(cmd)
	}
	if err := cmd.Start(); err != nil {
		closeAll()
		return nil, err
	}
	for _, w := range writers {
		w.Close() // the child holds them
	}
	go func() { d.werr = cmd.Wait(); close(d.exited) }()
	for k, s := range srcs {
		st := &pcmStream{ch: s.ch, lead: leads[k], blocks: make(chan []float32, pipeBlocks)}
		d.outs = append(d.outs, st)
		go st.pump(readers[k], d.quit)
	}
	after := in.StallAfter
	if after <= 0 {
		after = stallAfter
	}
	go d.yield(in.Busy, in.Limit, in.MaxRSS, after)
	return d, nil
}

// inputArgs: ffmpeg's options and inputs for a read of in from startMs for
// durMs (0: to the end), reading only a local file of a video container.
func inputArgs(in Input, startMs, durMs int64) []string {
	args := []string{"-hide_banner", "-nostats", "-nostdin", "-loglevel", "error",
		"-protocol_whitelist", "file", "-format_whitelist", formatWhitelist}
	window := func() {
		if startMs > 0 {
			args = append(args, "-ss", msArg(startMs))
		}
		if durMs > 0 {
			args = append(args, "-t", msArg(durMs))
		}
	}
	window()
	args = append(args, "-i", "file:"+in.Path)
	// an external track: shifted onto the file's timeline by its fit (the
	// players' -itsoffset), read with the audio demuxers only
	for _, e := range in.External {
		if math.Abs(e.OffsetMs) >= 0.5 {
			args = append(args, "-itsoffset", strconv.FormatFloat(math.Round(e.OffsetMs)/1000, 'f', -1, 64))
		}
		window()
		args = append(args, "-protocol_whitelist", "file", "-format_whitelist", media.AudioFormats, "-i", "file:"+e.Path)
	}
	return args
}

// mapArg is the -map of a source.
func mapArg(s source) string {
	if s.input > 0 {
		return strconv.Itoa(s.input) + ":a:0"
	}
	return "0:" + strconv.Itoa(s.idx)
}

// probeLeads says where each source's first decoded frame stands on the
// read's timeline (0: the window's start, the file's timeline for a read
// from the start), in frames at rate: positive, a stream that starts late
// (a container delay, an external track's fit; an input -ss that lands
// inside a frame) is led by that much silence; negative, the samples
// before 0 are dropped. It decodes the first frame of each, with the same
// inputs as the read, one output per source (one output with several
// streams ends at its first packet).
func probeLeads(ctx context.Context, ffmpeg string, in Input, srcs []source, startMs, durMs int64) ([]int, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "voclean-leads-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	args := inputArgs(in, startMs, durMs)
	outs := make([]string, len(srcs))
	for k, s := range srcs {
		outs[k] = filepath.Join(dir, strconv.Itoa(k)+".crc")
		args = append(args, "-map", mapArg(s), "-vn", "-sn", "-dn", "-c:a", "pcm_f32le", "-frames:a", "1",
			"-f", "framecrc", "file:"+outs[k])
	}
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	stderr := &tailBuffer{max: 8 << 10}
	cmd.Stderr = stderr
	media.LowPriority(cmd)
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg first frames: %w: %s", err, stderr.last())
	}
	leads := make([]int, len(srcs))
	for k, o := range outs {
		b, err := os.ReadFile(o)
		if err != nil {
			continue // no packet (an empty stream): no lead
		}
		if leads[k], err = parseLead(b); err != nil {
			return nil, err
		}
	}
	return leads, nil
}

// parseLead reads framecrc's first packet: its pts in the stream's time
// base, as frames at rate (no packet: 0).
func parseLead(out []byte) (int, error) {
	var num, den int64
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "#tb 0:"); ok { // #tb 0: 1/48000
			n, d, _ := strings.Cut(strings.TrimSpace(rest), "/")
			num, _ = strconv.ParseInt(n, 10, 64)
			den, _ = strconv.ParseInt(d, 10, 64)
			continue
		}
		if line == "" || line[0] == '#' {
			continue
		}
		// stream_index, dts, pts, duration, size, hash
		f := strings.Split(line, ",")
		if len(f) < 3 || num <= 0 || den <= 0 {
			return 0, fmt.Errorf("ffmpeg first frames: unreadable %q", line)
		}
		pts, err := strconv.ParseInt(strings.TrimSpace(f[2]), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("ffmpeg first frames: unreadable %q", line)
		}
		return int(math.Round(float64(pts) * float64(num) * rate / float64(den))), nil
	}
	return 0, nil
}

// pump reads the pipe into blocks until its end (or quit).
func (s *pcmStream) pump(r *os.File, quit <-chan struct{}) {
	defer r.Close()
	defer close(s.blocks)
	br := bufio.NewReaderSize(r, 64<<10)
	for left := s.lead; left > 0; { // a late stream: silence up to its start
		b := make([]float32, min(left, readFrames)*s.ch)
		left -= len(b) / s.ch
		select {
		case s.blocks <- b:
		case <-quit:
			return
		}
	}
	if s.lead < 0 { // an early one: what comes before 0 is dropped
		if _, err := br.Discard(-s.lead * s.ch * 4); err != nil {
			return
		}
	}
	raw := make([]byte, readFrames*s.ch*4)
	for {
		n, err := io.ReadFull(br, raw)
		frames := n / 4 / s.ch
		if frames > 0 {
			b := make([]float32, frames*s.ch)
			for i := range b {
				b[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
			}
			select {
			case s.blocks <- b:
			case <-quit:
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
				s.err = err
			}
			return
		}
	}
}

// read fills buf (interleaved, whole frames) from stream k and returns the
// frames read: fewer only at the stream's end.
func (d *decoder) read(k int, buf []float32) (int, error) {
	s := d.outs[k]
	want := len(buf) / s.ch * s.ch
	got := 0
	for got < want {
		if len(s.cur) == 0 {
			var b []float32
			ok := false
			d.waiting.Store(int32(k))
			select {
			case b, ok = <-s.blocks:
			case <-d.stall:
			}
			d.waiting.Store(-1)
			if d.stalled() {
				return got / s.ch, d.stallErr()
			}
			if !ok {
				return got / s.ch, s.err
			}
			d.taken.Add(1)
			s.cur = b
		}
		n := copy(buf[got:want], s.cur)
		s.cur = s.cur[n:]
		got += n
	}
	return got / s.ch, nil
}

// stallErr says why the read was ended.
func (d *decoder) stallErr() error {
	if d.interleaved.Load() {
		return ErrBadlyInterleaved
	}
	return ErrStalled
}

// lockstepStall: the DSP waits on an empty stream while another stream's
// queue is full — only the file's interleaving does that.
func (d *decoder) lockstepStall() bool {
	w := d.waiting.Load()
	if w < 0 || len(d.outs[w].blocks) > 0 {
		return false
	}
	for k, s := range d.outs {
		if k != int(w) && len(s.blocks) == cap(s.blocks) {
			return true
		}
	}
	return false
}

func (d *decoder) stalled() bool {
	select {
	case <-d.stall:
		return true
	default:
		return false
	}
}

// yield holds ffmpeg stopped while busy, kills it past limit of running
// (not stopped) time or past maxRSS bytes of resident memory (0: none),
// and ends a read that makes no progress for stallAfter of running time.
func (d *decoder) yield(busy func() bool, limit time.Duration, maxRSS int64, stallAfter time.Duration) {
	tick := time.NewTicker(min(yieldEvery, stallAfter/4))
	defer tick.Stop()
	paused := false
	var idle time.Duration // running time since the DSP last got a block
	lastTaken := d.taken.Load()
	if busy != nil && busy() { // at once: a short read must not slip through
		_ = media.PauseProcess(d.cmd.Process)
		paused = true
	}
	var ran time.Duration
	last := time.Now()
	for {
		select {
		case <-d.exited:
			return
		case <-tick.C:
		}
		now := time.Now()
		if !paused {
			ran += now.Sub(last)
			idle += now.Sub(last)
		}
		last = now
		if t := d.taken.Load(); t != lastTaken {
			lastTaken, idle = t, 0
		}
		if idle > stallAfter {
			d.interleaved.Store(d.lockstepStall())
			d.stallOnce.Do(func() { close(d.stall) })
			d.kill()
			return
		}
		if limit > 0 && ran > limit {
			d.kill()
			return
		}
		if maxRSS > 0 {
			if rss, err := media.ProcessRSS(d.cmd.Process.Pid); err == nil && rss > maxRSS {
				d.overMemory.Store(true)
				d.kill()
				return
			}
		}
		if busy == nil {
			continue
		}
		if b := busy(); b != paused {
			if b {
				_ = media.PauseProcess(d.cmd.Process)
			} else {
				_ = media.ResumeProcess(d.cmd.Process)
			}
			paused = b
		}
	}
}

// wait ends the read: everything left is dropped and ffmpeg waited for,
// its error with the last line it printed.
func (d *decoder) wait() error {
	d.stop()
	<-d.exited
	if d.stalled() {
		return d.stallErr()
	}
	if d.overMemory.Load() {
		return fmt.Errorf("%w (%d MB)", ErrDecoderMemory, d.maxRSS>>20)
	}
	if d.werr != nil {
		// killed by nobody here: the kernel's OOM killer
		if media.KilledBySignal(d.werr) && !d.killed.Load() {
			return fmt.Errorf("%w: ffmpeg decode: %w: %s", ErrDecoderMemory, d.werr, d.stderr.last())
		}
		return fmt.Errorf("ffmpeg decode: %w: %s", d.werr, d.stderr.last())
	}
	return nil
}

// kill ends ffmpeg from this side (resumed first: a stopped process is
// killed only once it runs).
func (d *decoder) kill() {
	d.killed.Store(true)
	_ = media.ResumeProcess(d.cmd.Process)
	_ = d.cmd.Process.Kill()
}

// abort kills ffmpeg and waits for it.
func (d *decoder) abort() {
	d.kill()
	d.stop()
	<-d.exited
}

// stop ends the pumps: those waiting to hand a block see quit, those
// reading see their pipe closed (never waits on a pipe something still
// holds open).
func (d *decoder) stop() {
	d.once.Do(func() {
		close(d.quit)
		for _, r := range d.readers {
			_ = r.Close()
		}
	})
}

func msArg(ms int64) string { return strconv.FormatFloat(float64(ms)/1000, 'f', 3, 64) }

// tailBuffer keeps the last max bytes written (an ffmpeg's stderr).
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) last() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := strings.TrimSpace(string(bytes.ToValidUTF8(t.buf, nil)))
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// StartOffsetMs returns where the file's timeline begins (ffprobe's
// format start_time, ms): the cleaned tracks start there, as ffmpeg
// presents every stream of the file from 0 (it subtracts this). 0 when
// unknown.
func StartOffsetMs(ctx context.Context, ffprobe, path string) (float64, error) {
	if ffprobe == "" {
		ffprobe = "ffprobe"
	}
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-protocol_whitelist", "file",
		"-show_entries", "format=start_time", "-of", "csv=p=0", "file:"+path).Output()
	if err != nil {
		return 0, err
	}
	v := strings.TrimSpace(string(out))
	if v == "" || v == "N/A" {
		return 0, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, err
	}
	return math.Round(f*1e6) / 1e3, nil
}
