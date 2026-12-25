package voclean

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"

	"github.com/antresol-app/antresol/internal/media"
)

// TitleSuffix marks a cleaned track's title (for clients without badges).
const TitleSuffix = " (очищено)"

// centre: the voice channel of 5.1 and 7.1 (FL FR FC …).
const centre = 2

// encodeCodec: E-AC3 448 kb/s for 5.1 (224 for stereo); 7.1 (beyond ffmpeg's E-AC3
// encoder) as AAC 768 kb/s.
func encodeCodec(ch int) []string {
	switch ch {
	case 8:
		return []string{"-c:a", "aac", "-b:a", "768k"}
	case 2:
		return []string{"-c:a", "eac3", "-b:a", "224k"}
	}
	return []string{"-c:a", "eac3", "-b:a", "448k"}
}

// Job is a voice-over to clean: the pair, the measured lag
// (Measure.LagMs) and the output file.
type Job struct {
	Pair
	LagMs float64
	// GainCap bounds the centre's fitted gain (GainCap of Measure.FrontGain;
	// 0: gainMax)
	GainCap float64
	// Inverted: the original is mixed in with its polarity inverted
	// (Measure.Inverted): it is inverted back before the fit, which takes
	// only what is that way up — the music and effects that are not stay
	Inverted bool
	Out      string
}

// Clean writes the cleaned version of each job's voice-over (Matroska
// audio): its original, LagMs earlier on the file's timeline, subtracted
// from the centre; the other channels are the voice-over's own samples
// (clipped to full scale). One ffmpeg reads the file once for all the
// jobs; the DSP runs in this goroutine; one encoder per job writes
// Out+".tmp", renamed to Out when complete. It returns each job's error:
// a job that fails (its encoder died) leaves no output and does not stop
// the others; a failed read (ErrBadlyInterleaved among others) fails them
// all. The cleaned tracks start where the file's timeline does
// (StartOffsetMs). The ffmpeg children run at the lowest CPU and I/O
// priority, each with one thread when in.OneThread says so; in.Busy holds
// the read while someone watches.
func Clean(ctx context.Context, ffmpeg string, in Input, jobs []Job) []error {
	return cleanAll(ctx, ffmpeg, in, jobs, encodeCodec)
}

// cleanAll cleans the stereo voice-overs over stereo originals with the
// speech model (ml.go) and the others by subtraction (clean), one after the
// other.
func cleanAll(ctx context.Context, ffmpeg string, in Input, jobs []Job, codec func(int) []string) []error {
	var sub, ml []Job
	var subAt, mlAt []int
	for i, j := range jobs {
		if stereoPair(j.Pair) && in.Speech != nil {
			ml, mlAt = append(ml, j), append(mlAt, i)
		} else {
			sub, subAt = append(sub, j), append(subAt, i)
		}
	}
	errs := make([]error, len(jobs))
	if len(sub) > 0 {
		for k, err := range clean(ctx, ffmpeg, in, sub, codec) {
			errs[subAt[k]] = err
		}
	}
	if len(ml) > 0 {
		for k, err := range cleanStereo(ctx, ffmpeg, in, ml, codec) {
			errs[mlAt[k]] = err
		}
	}
	return errs
}

type cleanJob struct {
	Job
	vk, ok  int // the streams' positions in the read
	ch, och int
	or      []float32 // the original's centre, queued for the lag
	dropOr  int
	sub     *Subtractor
	// stereo (stereoOver): the right channel's subtractor and the
	// original's fronts queued beside its centre (or); sub cleans the left
	stereo     bool
	subR       *Subtractor
	orL, orR   []float32
	cl, cr     []float32 // the fronts' blocks
	outL, outR []float32 // cleaned left and right not yet emitted
	cv, co     []float32
	pending    []float32
	enc        *encoder
	ended      bool
	tmp        string
	err        error
}

// fail ends a job: its encoder killed, its temp file removed.
func (c *cleanJob) fail(err error) {
	if c.err != nil {
		return
	}
	c.err, c.ended = err, true
	if c.enc != nil {
		c.enc.kill()
	}
	_ = os.Remove(c.tmp)
}

func clean(ctx context.Context, ffmpeg string, in Input, jobs []Job, codec func(int) []string) []error {
	errs := make([]error, len(jobs))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var cjs []*cleanJob // the jobs that can run, by position in jobs
	var at []int
	for i, j := range jobs {
		if why := layoutWhy(j.Pair, false); why != "" {
			errs[i] = fmt.Errorf("voclean: %s", why)
			continue
		}
		c := &cleanJob{Job: j, ch: j.Vo.Channels, och: j.Orig.Channels,
			sub: NewSubtractor(rate), cv: make([]float32, readFrames), co: make([]float32, readFrames), tmp: j.Out + ".tmp"}
		if stereoOver(j.Pair) {
			c.stereo = true
			c.sub, c.subR = NewSubtractor2(rate), NewSubtractor2(rate)
			c.subR.SetGainCap(j.GainCap)
			c.cl, c.cr = make([]float32, readFrames), make([]float32, readFrames)
		}
		c.sub.SetGainCap(j.GainCap)
		c.leadIn(int(math.Round(j.LagMs * rate / 1000)))
		title := j.Vo.Title + TitleSuffix
		if j.Vo.Title == "" {
			title = "Очищено"
		}
		var err error
		if c.enc, err = startEncoder(ctx, ffmpeg, c.ch, codec(c.ch), j.Vo.Lang, title, c.tmp, in.OneThread); err != nil {
			c.fail(err)
		}
		cjs, at = append(cjs, c), append(at, i)
	}
	defer func() {
		for k, c := range cjs {
			errs[at[k]] = c.err
		}
	}()
	live := func() bool {
		for _, c := range cjs {
			if c.err == nil {
				return true
			}
		}
		return false
	}
	failAll := func(err error) {
		for _, c := range cjs {
			c.fail(err)
		}
	}
	if !live() {
		return errs
	}
	pairs := make([]Pair, len(cjs))
	idx := make([]int, len(cjs))
	for k, c := range cjs {
		pairs[k], idx[k] = c.Pair, k
	}
	srcs, pos := streamsOf(pairs, idx)
	for k, c := range cjs {
		c.vk, c.ok = pos[k][0], pos[k][1]
	}
	dec, err := startDecoder(ctx, ffmpeg, in, srcs, 0, 0)
	if err != nil {
		failAll(err)
		return errs
	}
	bufs := make([][]float32, len(srcs))
	ns := make([]int, len(srcs))
	for k, s := range srcs {
		bufs[k] = make([]float32, readFrames*s.ch)
	}
	frames := 0 // frames cleaned
	for live() {
		any, most := false, 0
		for k := range srcs {
			n, err := dec.read(k, bufs[k])
			if err != nil {
				dec.abort()
				failAll(err)
				return errs
			}
			ns[k] = n
			any, most = any || n > 0, max(most, n)
		}
		if !any {
			break
		}
		if frames += most; in.Progress != nil {
			in.Progress(float64(frames) / rate)
		}
		for _, c := range cjs {
			if err := c.step(bufs[c.vk][:ns[c.vk]*c.ch], bufs[c.ok][:ns[c.ok]*c.och]); err != nil {
				c.fail(err)
			}
		}
	}
	if !live() { // every job failed on its own: the read is not needed
		dec.abort()
		return errs
	}
	for _, c := range cjs {
		if err := c.finish(); err != nil {
			c.fail(err)
		}
	}
	if err := dec.wait(); err != nil {
		failAll(err)
		return errs
	}
	for _, c := range cjs {
		if c.err != nil {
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
	return errs
}

// leadIn lines the original up with the voice-over: vo[t] pairs with
// orig[t − lag]. A late voice-over (lag > 0) gets lag zeros of the original
// first, on the centre and, for a stereo voice-over, on both sides alike:
// stepStereo reads the sides at the centre's indexes, so the three stay the
// same length. An early one (lag < 0) drops the original's head.
func (c *cleanJob) leadIn(lag int) {
	if lag <= 0 {
		c.dropOr = -lag
		return
	}
	c.or = make([]float32, lag)
	if c.stereo {
		c.orL, c.orR = make([]float32, lag), make([]float32, lag)
	}
}

// step takes the next blocks of the voice-over and its original.
func (c *cleanJob) step(vb, ob []float32) error {
	if c.ended {
		return nil
	}
	nv := len(vb) / c.ch
	no := len(ob) / c.och
	skip := min(c.dropOr, no)
	c.dropOr -= skip
	for i := skip; i < no; i++ {
		o := ob[i*c.och+centre]
		if c.Inverted {
			o = -o
		}
		c.or = append(c.or, o)
		if c.stereo {
			c.orL = append(c.orL, ob[i*c.och])
			c.orR = append(c.orR, ob[i*c.och+1])
		}
	}
	if nv == 0 {
		return c.finish()
	}
	if c.stereo {
		return c.stepStereo(vb, nv)
	}
	for i := range nv {
		c.cv[i] = vb[i*c.ch+centre]
		if i < len(c.or) {
			c.co[i] = c.or[i]
		} else {
			c.co[i] = 0 // the original ended first
		}
	}
	c.or = c.or[:copy(c.or, c.or[min(nv, len(c.or)):])]
	c.pending = append(c.pending, vb...)
	return c.emit(c.sub.Process(c.cv[:nv], c.co[:nv]))
}

// stepStereo: the left and the right each have the original's centre
// subtracted, fitted together with the original's front of their side.
func (c *cleanJob) stepStereo(vb []float32, nv int) error {
	vl, vr := c.cv[:nv], make([]float32, nv)
	for i := range nv {
		vl[i], vr[i] = vb[i*2], vb[i*2+1]
		if i < len(c.or) {
			c.co[i], c.cl[i], c.cr[i] = c.or[i], c.orL[i], c.orR[i]
		} else {
			c.co[i], c.cl[i], c.cr[i] = 0, 0, 0 // the original ended first
		}
	}
	k := min(nv, len(c.or))
	c.or = c.or[:copy(c.or, c.or[k:])]
	c.orL = c.orL[:copy(c.orL, c.orL[k:])]
	c.orR = c.orR[:copy(c.orR, c.orR[k:])]
	c.pending = append(c.pending, vb...)
	l := c.sub.Process2(vl, c.co[:nv], c.cl[:nv])
	r := c.subR.Process2(vr, c.co[:nv], c.cr[:nv])
	return c.emitStereo(l, r)
}

// emitStereo writes the frames whose left and right are both cleaned.
func (c *cleanJob) emitStereo(l, r []float32) error {
	c.outL, c.outR = append(c.outL, l...), append(c.outR, r...)
	m := min(len(c.outL), len(c.outR))
	p := c.pending[:m*2]
	for i := range m {
		p[i*2], p[i*2+1] = min(max(c.outL[i], -1), 1), min(max(c.outR[i], -1), 1)
	}
	if err := c.enc.write(p); err != nil {
		return err
	}
	c.pending = c.pending[:copy(c.pending, c.pending[m*2:])]
	c.outL, c.outR = c.outL[:copy(c.outL, c.outL[m:])], c.outR[:copy(c.outR, c.outR[m:])]
	return nil
}

// finish flushes the voice-over at its end (once).
func (c *cleanJob) finish() error {
	if c.ended {
		return nil
	}
	c.ended = true
	if c.stereo {
		if err := c.emitStereo(c.sub.Flush(), c.subR.Flush()); err != nil {
			return err
		}
		if len(c.pending) != 0 {
			return errors.New("voclean: output shorter than the voice-over")
		}
		return nil
	}
	if err := c.emit(c.sub.Flush()); err != nil {
		return err
	}
	if len(c.pending) != 0 {
		return errors.New("voclean: output shorter than the voice-over")
	}
	return nil
}

// emit writes the frames whose cleaned centre is ready, clipped to full
// scale.
func (c *cleanJob) emit(out []float32) error {
	m := len(out)
	p := c.pending[:m*c.ch]
	for i := range m {
		p[i*c.ch+centre] = out[i]
	}
	for i, v := range p {
		p[i] = min(max(v, -1), 1)
	}
	if err := c.enc.write(p); err != nil {
		return err
	}
	c.pending = c.pending[:copy(c.pending, c.pending[m*c.ch:])]
	return nil
}

// encoder is an ffmpeg encoding interleaved f32le PCM from its stdin.
type encoder struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	w      *bufio.Writer
	stderr *tailBuffer
	raw    []byte
	waited bool
}

func startEncoder(ctx context.Context, ffmpeg string, ch int, codec []string, lang, title, out string, oneThread bool) (*encoder, error) {
	layout := "5.1(side)"
	switch ch {
	case 8:
		layout = "7.1"
	case 2:
		layout = "stereo"
	case 3:
		layout = "3.0"
	}
	args := []string{"-hide_banner", "-nostats", "-loglevel", "error", "-protocol_whitelist", "pipe,file",
		"-f", "f32le", "-ar", strconv.Itoa(rate), "-ch_layout", layout, "-i", "pipe:0", "-map", "0:a"}
	args = append(args, codec...)
	if lang != "" {
		args = append(args, "-metadata:s:a:0", "language="+lang)
	}
	args = append(args, "-metadata:s:a:0", "title="+title, "-f", "matroska", "-y", "file:"+out)
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	e := &encoder{cmd: cmd, stderr: &tailBuffer{max: 8 << 10}}
	cmd.Stderr = e.stderr
	media.LowPriority(cmd)
	if oneThread {
		media.SingleThread(cmd) // the output is the last argument
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	e.in, e.w = in, bufio.NewWriterSize(in, 256<<10)
	return e, nil
}

func (e *encoder) write(samples []float32) error {
	if cap(e.raw) < len(samples)*4 {
		e.raw = make([]byte, len(samples)*4)
	}
	raw := e.raw[:len(samples)*4]
	for i, v := range samples {
		binary.LittleEndian.PutUint32(raw[i*4:], math.Float32bits(v))
	}
	if _, err := e.w.Write(raw); err != nil {
		return e.fail(err)
	}
	return nil
}

func (e *encoder) close() error {
	if err := e.w.Flush(); err != nil {
		return e.fail(err)
	}
	if err := e.in.Close(); err != nil {
		return e.fail(err)
	}
	e.waited = true
	if err := e.cmd.Wait(); err != nil {
		return fmt.Errorf("ffmpeg encode: %w: %s", err, e.stderr.last())
	}
	return nil
}

// fail: a write to the encoder failed (it exited: a full disk, an
// unwritable folder): its own error says why.
func (e *encoder) fail(err error) error {
	_ = e.in.Close()
	e.waited = true
	if werr := e.cmd.Wait(); werr != nil {
		return fmt.Errorf("ffmpeg encode: %w: %s", werr, e.stderr.last())
	}
	return fmt.Errorf("ffmpeg encode: %w", err)
}

// kill ends an encoder whose job failed elsewhere.
func (e *encoder) kill() {
	if e.waited {
		return
	}
	e.waited = true
	_ = e.in.Close()
	_ = e.cmd.Process.Kill()
	_ = e.cmd.Wait()
}
