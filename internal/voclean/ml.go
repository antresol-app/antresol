package voclean

// Cleaning a stereo voice-over over a stereo original with the speech model.
// The model hears only the ORIGINAL's mid (L+R)/2 and gives its speech; the
// voice-over's mid then has that speech taken out at the level the original is
// mixed at, fitted per band (NewSpeechSubtractor). The voice-over's side
// (L−R)/2 is left as it is.
//
// The read and the model are one pipeline in bounded memory: the model's
// input is pulled from the decoder (speechFeed.Read), which queues each block
// beside it, and its output, seconds behind, takes them off the queue again
// (speechFeed.Write) and cleans them. The two run in goroutines of their own
// (os/exec's), so the queue's bound is the only backpressure; it holds more
// than the model ever keeps back.

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/antresol-app/antresol/internal/audioml"
)

// MethodML: cleaned with the speech model.
const MethodML = "ml"

// SpeechFunc is audioml.Helper.Speech with its model: in is mono float32 LE
// at 48 kHz, out receives as many samples of its speech.
type SpeechFunc func(ctx context.Context, in io.Reader, out io.Writer, o audioml.Options) error

// speechQueue: blocks between the model's input and output (≈ 30 s; the model
// keeps back under 10).
const speechQueue = 30 * rate / readFrames

// stereoJob is one voice-over of a cleanStereo.
type stereoJob struct {
	Job
	vk  int // the voice-over's position in the read
	sub *Subtractor
	// split: no voice-over, the track is its own original: its speech apart
	// (stepSplit)
	split bool
	drop  int // samples of the original still to skip (an early one)
	// queued, aligned: the voice-over's mid and side, the original's mid and
	// its speech
	vm, vs, or, sp []float32
	// side of the frames whose mid is still in the subtractor
	pending []float32
	out     []float32
	enc     *encoder
	tmp     string
	err     error
}

func (c *stereoJob) fail(err error) {
	if c.err != nil {
		return
	}
	c.err = err
	if c.enc != nil {
		c.enc.kill()
	}
	_ = os.Remove(c.tmp)
}

// speechBlock is what the model's output for a block is applied to: the
// original's mid fed to it and each stream's frames.
type speechBlock struct {
	or []float32
	vo [][]float32 // by stream position, interleaved stereo
}

// speechFeed is the model's source and destination. Its two methods run in
// goroutines of the helper's, which may outlive the run on an error: what
// they share with cleanOverOriginal is under mu (Write) or atomic (Read).
// Cancelling ctx ends both: the feed stops waiting, the decoder and the
// encoders are killed, so nothing blocked on either end stays blocked.
type speechFeed struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	closed bool // the run is over: no more writing to the jobs
	noJobs bool // Write ended the run: every job had failed on its own
	dec    *decoder
	srcs   []source
	orig   int // the original's position in the read
	queue  chan speechBlock
	jobs   []*stereoJob

	in     []byte // of the block being fed
	decErr atomic.Pointer[error]
	ended  atomic.Bool

	cur    *speechBlock
	speech []byte // of the model's output not yet used

	progress func(sec float64) // Input.Progress
	frames   int               // cleaned
}

// Read feeds the model the original's mid, block by block.
func (f *speechFeed) Read(p []byte) (int, error) {
	for len(f.in) == 0 {
		if err := f.decErr.Load(); err != nil {
			return 0, *err
		}
		if f.ended.Load() {
			return 0, io.EOF
		}
		if err := f.ctx.Err(); err != nil {
			return 0, err
		}
		b := speechBlock{vo: make([][]float32, len(f.srcs))}
		frames := 0
		var orig []float32
		for k, s := range f.srcs {
			buf := make([]float32, readFrames*s.ch)
			n, err := f.dec.read(k, buf)
			if err != nil {
				if f.ctx.Err() != nil { // killed from here
					return 0, f.ctx.Err()
				}
				f.decErr.Store(&err)
				return 0, err
			}
			frames = max(frames, n)
			b.vo[k] = buf[:n*s.ch]
			if k == f.orig {
				orig = b.vo[k]
			}
		}
		if frames == 0 {
			f.ended.Store(true)
			return 0, io.EOF
		}
		// the original that ends first is silence from there
		b.or = make([]float32, frames)
		for i := range len(orig) / 2 {
			b.or[i] = (orig[2*i] + orig[2*i+1]) / 2
		}
		select {
		case f.queue <- b:
		case <-f.ctx.Done():
			return 0, f.ctx.Err()
		}
		f.in = make([]byte, 4*frames)
		for i, v := range b.or {
			binary.LittleEndian.PutUint32(f.in[4*i:], math.Float32bits(v))
		}
	}
	n := copy(p, f.in)
	f.in = f.in[n:]
	return n, nil
}

// Write takes the model's speech and cleans the blocks it completes. An error
// (no job left) ends the model.
func (f *speechFeed) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, errors.New("voclean: the run is over")
	}
	f.speech = append(f.speech, p...)
	used := 0
	for {
		if f.cur == nil {
			select {
			case b := <-f.queue:
				f.cur = &b
			default:
			}
		}
		if f.cur == nil || len(f.speech)-used < 4*len(f.cur.or) {
			break
		}
		sp := make([]float32, len(f.cur.or))
		for i := range sp {
			sp[i] = math.Float32frombits(binary.LittleEndian.Uint32(f.speech[used+4*i:]))
		}
		used += 4 * len(sp)
		if f.frames += len(sp); f.progress != nil {
			f.progress(float64(f.frames) / rate)
		}
		live := false
		for _, c := range f.jobs {
			if c.err != nil {
				continue
			}
			if err := c.step(f.cur.vo[c.vk], f.cur.or, sp); err != nil {
				c.fail(err)
				continue
			}
			live = true
		}
		f.cur = nil
		if !live {
			// (not so when the run's end is what killed the encoders)
			if f.ctx.Err() == nil {
				f.noJobs = true
				f.cancel() // the model is not needed
			}
			return 0, errors.New("voclean: no job left")
		}
	}
	f.speech = f.speech[:copy(f.speech, f.speech[used:])]
	return len(p), nil
}

// step takes the next frames of the voice-over, and the original's mid and
// speech of the same stretch of the file.
func (c *stereoJob) step(vo, or, sp []float32) error {
	if c.split {
		return c.stepSplit(vo, sp)
	}
	for i := range len(vo) / 2 {
		c.vm = append(c.vm, (vo[2*i]+vo[2*i+1])/2)
		c.vs = append(c.vs, (vo[2*i]-vo[2*i+1])/2)
	}
	k := min(c.drop, len(or))
	c.drop -= k
	c.or, c.sp = append(c.or, or[k:]...), append(c.sp, sp[k:]...)
	return c.process(min(len(c.vm), len(c.or)))
}

// process cleans the first n frames queued.
func (c *stereoJob) process(n int) error {
	if n == 0 {
		return nil
	}
	c.pending = append(c.pending, c.vs[:n]...)
	mid := c.sub.ProcessSpeech(c.vm[:n], c.or[:n], c.sp[:n])
	c.vm = c.vm[:copy(c.vm, c.vm[n:])]
	c.vs = c.vs[:copy(c.vs, c.vs[n:])]
	c.or = c.or[:copy(c.or, c.or[n:])]
	c.sp = c.sp[:copy(c.sp, c.sp[n:])]
	return c.emit(mid)
}

// emit writes the frames whose mid is cleaned: L = mid + side, R = mid − side,
// clipped to full scale.
func (c *stereoJob) emit(mid []float32) error {
	c.out = c.out[:0]
	for i, m := range mid {
		s := c.pending[i]
		c.out = append(c.out, min(max(m+s, -1), 1), min(max(m-s, -1), 1))
	}
	c.pending = c.pending[:copy(c.pending, c.pending[len(mid):])]
	return c.enc.write(c.out)
}

// finish cleans what is queued (the original over: silence) and flushes.
func (c *stereoJob) finish() error {
	for len(c.or) < len(c.vm) {
		c.or, c.sp = append(c.or, 0), append(c.sp, 0)
	}
	if err := c.process(len(c.vm)); err != nil {
		return err
	}
	if err := c.emit(c.sub.Flush()); err != nil {
		return err
	}
	if len(c.pending) != 0 {
		return errors.New("voclean: output shorter than the voice-over")
	}
	return nil
}

// cleanStereo is Clean for stereo voice-overs over stereo originals: a read
// and a model run per original, shared by the voice-overs over it.
func cleanStereo(ctx context.Context, ffmpeg string, in Input, jobs []Job, codec func(int) []string) []error {
	errs := make([]error, len(jobs))
	byOrig := map[int][]int{}
	for i, j := range jobs {
		byOrig[j.Orig.Index] = append(byOrig[j.Orig.Index], i)
	}
	for _, at := range byOrig {
		group := make([]Job, len(at))
		for k, i := range at {
			group[k] = jobs[i]
		}
		for k, err := range cleanOverOriginal(ctx, ffmpeg, in, group, codec) {
			errs[at[k]] = err
		}
	}
	return errs
}

func cleanOverOriginal(ctx context.Context, ffmpeg string, in Input, jobs []Job, codec func(int) []string) (errs []error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cjs := make([]*stereoJob, len(jobs))
	pairs := make([]Pair, len(jobs))
	idx := make([]int, len(jobs))
	for i, j := range jobs {
		cjs[i] = &stereoJob{Job: j, sub: NewSpeechSubtractor(rate), tmp: j.Out + ".tmp"}
		cjs[i].sub.SetGainCap(j.GainCap)
		pairs[i], idx[i] = j.Pair, i
	}
	errs = make([]error, len(jobs))
	defer func() {
		for i, c := range cjs {
			errs[i] = c.err
		}
	}()
	failAll := func(err error) {
		for _, c := range cjs {
			c.fail(err)
		}
	}
	srcs, pos := streamsOf(pairs, idx)
	for i, c := range cjs {
		c.vk = pos[i][0]
		if lag := int(math.Round(c.LagMs * rate / 1000)); lag > 0 {
			c.or, c.sp = make([]float32, lag), make([]float32, lag)
		} else {
			c.drop = -lag
		}
		title := c.Vo.Title + TitleSuffix
		if c.Vo.Title == "" {
			title = "Очищено"
		}
		var err error
		if c.enc, err = startEncoder(ctx, ffmpeg, 2, codec(2), c.Vo.Lang, title, c.tmp, in.OneThread); err != nil {
			// none of them may be left without an error: the encoders
			// started are ended and waited for
			failAll(err)
			return errs
		}
	}
	dec, err := startDecoder(ctx, ffmpeg, in, srcs, 0, 0)
	if err != nil {
		failAll(err)
		return errs
	}
	feed := &speechFeed{ctx: ctx, cancel: cancel, dec: dec, srcs: srcs, orig: pos[0][1], queue: make(chan speechBlock, speechQueue), jobs: cjs, progress: in.Progress}
	// the source is closed on a cancel (the encoders end with ctx themselves)
	stop := context.AfterFunc(ctx, func() {
		dec.kill()
		dec.stop()
	})
	defer stop()
	speech, kept := in.Speech, in.keptPath(jobs[0].Orig.Index)
	if kept != "" {
		speech = resumable(speech, kept, in.Resumed)
	}
	err = speech(ctx, feed, feed, audioml.Options{OneThread: in.OneThread, Busy: in.Busy, Limit: in.Limit})
	if err != nil {
		cancel() // before the lock: a Write blocked on an encoder ends with it
	}
	feed.mu.Lock()
	feed.closed = true
	noJobs := feed.noJobs
	feed.mu.Unlock()
	if err != nil {
		dec.abort()
		// a read that failed is the cause
		if de := feed.decErr.Load(); de != nil {
			err = *de
		}
		failAll(err)
		// the run's error wins over an encoder's: a write under way when the
		// model died ends with the encoder killed by this run's end, and the
		// model's death is what the worker must count. Unless the encoders'
		// failures are what ended the run.
		if !noJobs {
			for _, c := range cjs {
				c.err = err
			}
		}
		return errs
	}
	if err := dec.wait(); err != nil {
		failAll(err)
		return errs
	}
	if !feed.ended.Load() || len(feed.queue) > 0 || feed.cur != nil {
		failAll(errors.New("voclean: the speech model ended before the audio"))
		return errs
	}
	for _, c := range cjs {
		if c.err != nil {
			continue
		}
		if err := c.finish(); err != nil {
			c.fail(err)
			continue
		}
		if err := c.enc.close(); err != nil {
			c.fail(err)
			continue
		}
		if err := os.Rename(c.tmp, c.Out); err != nil {
			c.fail(err)
		}
	}
	// (a track that failed on its own is tried again with the speech kept)
	if kept != "" && !slices.ContainsFunc(cjs, func(c *stereoJob) bool { return c.err != nil }) {
		_ = os.Remove(kept)
	}
	return errs
}
