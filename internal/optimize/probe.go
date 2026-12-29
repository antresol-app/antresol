package optimize

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/media"
)

// probeMarker is in the name of every probe encode of a job:
// ".<srcbase>.vault-probe-<jobID>-<n>.mkv", next to the source (the same
// folder as the encode's temp file, so the same filesystem). Only a file that
// carries it with the job's id is ever removed as a probe file.
const probeMarker = ".vault-probe-"

// probeName is the n-th probe encode of job jobID of src.
func probeName(src string, jobID int64, n int) string {
	return filepath.Join(filepath.Dir(src), "."+filepath.Base(src)+probeMarker+strconv.FormatInt(jobID, 10)+"-"+strconv.Itoa(n)+".mkv")
}

// isProbeOf reports whether the file name is a probe encode of job jobID:
// hidden, the marker with the job's id, a number, ".mkv".
func isProbeOf(name string, jobID int64) bool {
	mark := probeMarker + strconv.FormatInt(jobID, 10) + "-"
	i := strings.LastIndex(name, mark)
	if !strings.HasPrefix(name, ".") || i < 0 || !strings.HasSuffix(name, ".mkv") {
		return false
	}
	n := strings.TrimSuffix(name[i+len(mark):], ".mkv")
	_, err := strconv.Atoi(n)
	return err == nil && n != "" && !strings.HasPrefix(n, "-") && !strings.HasPrefix(n, "+")
}

// removeProbes removes every probe encode job jobID left next to src: those
// of a round that was cut short, or of a run a crash ended (Recover).
func (w *Worker) removeProbes(src string, jobID int64) {
	if src == "" {
		return
	}
	dir := filepath.Dir(src)
	ents, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			w.Log.Warn("optimize: look for probe files", "dir", dir, "err", err)
		}
		return
	}
	for _, e := range ents {
		if e.Type().IsRegular() && isProbeOf(e.Name(), jobID) {
			w.removeProbe(filepath.Join(dir, e.Name()))
		}
	}
}

func (w *Worker) removeProbe(p string) {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		w.Log.Warn("optimize: remove probe file", "path", p, "err", err)
	}
}

// statsPrefix starts the name of a job's folder of measurement logs in the
// worker's temp folder: "optimize-quality-<jobID>-<random>".
const statsPrefix = "optimize-quality-"

func (w *Worker) tmpRoot() string {
	if w.TmpDir != "" {
		return w.TmpDir
	}
	return os.TempDir()
}

// removeStats removes the measurement log folders of job jobID that a crash
// left in the temp folder.
func (w *Worker) removeStats(jobID int64) {
	root := w.tmpRoot()
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	prefix := statsPrefix + strconv.FormatInt(jobID, 10) + "-"
	for _, e := range ents {
		if e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
			if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
				w.Log.Warn("optimize: remove measurement logs", "dir", e.Name(), "err", err)
			}
		}
	}
}

// qualityProbe is what the probes of a picture settled. All are the file's
// 10 s windows (ParseVideoPackets), Windows the ones probed. Choice is
// Search's. When it is OK, Rate is what the picture is encoded at, CropRight
// and CropBottom the padding the encoder adds (the first probe showed it),
// Est the file's size to expect. Report sums up the probes of the chosen
// value (of the last value probed when none was chosen). Ran is how long the
// probes ran, the time the turn held them stopped left out (also when they
// failed or were stopped).
type qualityProbe struct {
	All, Windows          []media.QWindow
	Mode                  string
	Choice                Choice
	Rate                  media.RateControl
	CropRight, CropBottom int
	Est                   int64
	Report                QualityReport
	Ran                   time.Duration
}

// reusedChoice is the choice a job already made, when it can be encoded at
// again without probing: the job was queued again after its probes (a window
// closed, the server stopped), its file and parameters did not change (the
// stamp, which run checks first), and the encoder is the one the probes ran
// on (encoderKey: the same QP looks different on another GPU, and the crop is
// that encoder's padding) in the same rate mode, and the report keeps the
// windows the probes measured (verify measures those again; a report from
// before they were kept is probed again).
// ok is false when the probes must run.
// encoderKey names an encoder as the probes' choice holds for it: its mode,
// render node and rate mode ("cpu" for libx265). QSV is "qsv2": its probes
// up to v0.8.62 decoded the windows with the QSV decoder, which misplaces
// the frames after a seek (media.OptimizeWindowArgs), and the choices they
// stored ("qsv|...") were made on misaligned measurements; they no longer
// match, so those jobs are probed again.
func encoderKey(enc media.OptimizeEncoder) string {
	mode := enc.Mode
	switch mode {
	case media.HWQSV:
		mode = "qsv2"
	case media.HWVAAPI:
	default:
		mode = "cpu"
	}
	return mode + "|" + enc.Device + "|" + enc.QualityMode()
}

func reusedChoice(j Job, enc media.OptimizeEncoder) (qualityProbe, bool) {
	r := j.Quality
	if r == nil || r.Value <= 0 || len(r.ProbeWindows) == 0 || r.Encoder != encoderKey(enc) || r.Mode != enc.QualityMode() || r.Tier != tierName(j.Params.Quality) {
		return qualityProbe{}, false
	}
	rate := media.RateControl{Mode: r.Mode, Value: r.Value}
	if r.Mode == media.RateVBR {
		b := int64(r.Value) * 1000
		rate = media.RateControl{Mode: media.RateVBR, Bitrate: b, MaxRate: max(r.MaxRate, b)}
	}
	return qualityProbe{Mode: r.Mode, Choice: Choice{Value: r.Value, OK: true}, Rate: rate,
		CropRight: r.CropRight, CropBottom: r.CropBottom, Est: j.EstAfter, Report: *r}, true
}

// probeRate is the rate control of value in mode: a quality parameter, or
// for RateVBR a bit rate in kbit/s, whose ceiling is three times as much
// but no more than the source's heaviest window (heaviest, bit/s; 0 unknown)
// and never under the rate itself.
func probeRate(mode string, value int, heaviest int64) media.RateControl {
	if mode != media.RateVBR {
		return media.RateControl{Mode: mode, Value: value}
	}
	b := int64(value) * 1000
	ceil := 3 * b
	if heaviest > 0 {
		ceil = min(ceil, heaviest)
	}
	return media.RateControl{Mode: media.RateVBR, Bitrate: b, MaxRate: max(ceil, b)}
}

// seekMs is where a measurement reads the window that starts at startMs of
// the picture v: halfway between the two frames around the start, by the
// exact frame rate (v.Rate) on a grid of frames from the file's start (the
// point -ss counts from), in whole ms. Two files seeked there land on the
// same frame whatever their containers round a timestamp to (an MP4's
// 1/24000 against Matroska's milliseconds), so the pairing by frame number
// holds; a point on or next to a frame would be kept in one file and dropped
// in the other. The arithmetic is in integers: no drift on a long file.
// With no rate known, or one that is not a film's (under 1 or over 240 a
// second: r_frame_rate's 1000/1 of a variable-rate Matroska), it is startMs.
// The probes read their windows from the same point, so a probe and the
// check of the result measure the same frames.
func seekMs(v media.VideoStream, startMs int64) int64 {
	num, den := v.Rate.Num, v.Rate.Den
	if num <= 0 || den <= 0 || num < den || num > 240*den || startMs < 0 {
		return startMs
	}
	// the frame at or before the start: k = floor(start * num / den) (s)
	k := startMs * num / (1000 * den)
	// (k + 1/2) * den / num s = (2k+1) * 1000 * den / (2 num) ms, rounded
	x := (2*k + 1) * 1000 * den
	return (x + num) / (2 * num)
}

// heaviestRate is the bit rate of the heaviest of the windows, 0 with none.
func heaviestRate(all []media.QWindow) int64 {
	var top int64
	for _, w := range all {
		if w.DurMs > 0 {
			top = max(top, w.Bytes*8*1000/w.DurMs)
		}
	}
	return top
}

// maxPad is the most an encoder is taken to pad the picture by (its block
// size; AMD pads 1080 rows to 1088): a probe encode whose picture is larger
// than asked by this much or more, or smaller, is a wrong encode.
const maxPad = 64

// probeQuality chooses what the picture of src (size bytes) is encoded at,
// holding the whole file's estimate to the minimum saving minSavingPct (none
// for a manual job, worthProbed):
// it finds the windows to probe (packet sizes, keyframe luma), then Search
// encodes them with enc as the encode would and measures them against the
// source, round after round, until the quality parameter is found. Every
// command runs at the lowest priority, stands still while the turn holds
// and is killed when the turn's window closes (errWindowClosed) or ctx
// ends (its cause). The probe files go after each window and on every way
// out; the measurement logs go to a folder of the job in the worker's temp
// folder, removed at the end. The probes are work on the CPU (onCPU) but
// for their encodes on a GPU, which stand by the turn's own slot: the CPU's
// is held for all of them, the encodes and the measurements interleaved
// too tightly to give it back between (another task's job would then run
// between every two windows).
func (w *Worker) probeQuality(ctx context.Context, turn heavy.Turn, j Job, src string, size int64, pr media.ProbeResult,
	d Decision, enc media.OptimizeEncoder, minSavingPct int, manual bool) (q qualityProbe, err error) {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// the time the probes ran: each command asks hold on every tick, and
	// what the turn said holds until the next one
	// (the windows that run at once ask it each, hence the lock)
	began, last := time.Now(), time.Now()
	var held time.Duration
	paused := false
	var holdMu sync.Mutex
	holdBy := func(base func() bool) func() bool {
		return func() bool {
			holdMu.Lock()
			defer holdMu.Unlock()
			now := time.Now()
			if paused {
				held += now.Sub(last)
			}
			last = now
			if turn.Expired() {
				stop(errWindowClosed)
			}
			paused = base()
			return paused
		}
	}
	cpuBase, cpuDone := turn.CPU()
	defer cpuDone()
	// hold for the work on the CPU, encHold for the probe encodes
	hold, encHold := holdBy(cpuBase), holdBy(turn.Hold)
	if !gpuEncoder(enc) {
		encHold = hold
	}
	w.waitGo(ctx, hold)
	defer func() {
		holdMu.Lock()
		defer holdMu.Unlock()
		if paused {
			held += time.Since(last)
		}
		q.Ran = max(time.Since(began)-held, 0)
		if cause := context.Cause(ctx); ctx.Err() != nil && cause != nil {
			err = cause
		}
	}()
	defer w.removeProbes(src, j.ID)

	v := *pr.Video
	dur := pr.DurationMs
	if err := os.MkdirAll(w.tmpRoot(), 0o755); err != nil {
		return q, err
	}
	stats, err := os.MkdirTemp(w.tmpRoot(), statsPrefix+strconv.FormatInt(j.ID, 10)+"-")
	if err != nil {
		return q, err
	}
	defer os.RemoveAll(stats)

	w.setPhase(j.ID, PhaseScan)
	var startSec float64 // ffprobe's packet times count from 0, not from the file's start
	if pr.StartMs != nil {
		startSec = *pr.StartMs / 1000
	}
	q.All, q.Windows, err = w.pictureWindows(ctx, hold, src, v.Index, dur, startSec, w.windowPar(j.ID), func(pct int) { w.setPhasePct(j.ID, PhaseScan, pct) })
	if err != nil {
		return q, err
	}
	w.setPhase(j.ID, PhaseProbe)
	planned, encoded := plannedProbes(enc.QualityMode(), q.Windows), 0
	q.Mode = enc.QualityMode()
	heaviest := heaviestRate(q.All)
	has := w.filters(ctx)

	ov := optimizeVideo(pr, d)
	outW, outH := intendedSize(pr, d)
	par := w.windowPar(j.ID)
	cropKnown := false
	n := 0
	started := time.Now()
	// what each value measured of each window (by StartMs): the dark
	// windows of the lift refs' round are not encoded again when the
	// search comes to the best end
	measured := map[int]map[int64]ProbeResult{}
	// cropFrom reads the encoder's padding from the first probe encode;
	// the windows after it are encoded cropped
	cropFrom := func(ctx context.Context, name string) error {
		if cropKnown {
			return nil
		}
		cw, ch, err := w.decodedSize(ctx, hold, name, "v:0")
		if err != nil {
			return err
		}
		if cw < outW || ch < outH || cw-outW >= maxPad || ch-outH >= maxPad {
			return &jobFailure{reasonVerify, fmt.Sprintf("the probe encode is %dx%d, want %dx%d", cw, ch, outW, outH)}
		}
		ov.CropRight, ov.CropBottom, cropKnown = cw-outW, ch-outH, true
		return nil
	}
	// one probe window: its name and its measurement folder are numbered
	// in the order of the windows, as one after another would number them
	type task struct {
		win  media.QWindow
		name string
		n    int
	}
	runOne := func(ctx context.Context, t task, ov media.OptimizeVideo, afterEncode func() error) (ProbeResult, error) {
		r, err := w.probeWindow(ctx, encHold, hold, src, t.name, t.win, seekMs(v, t.win.StartMs), ov, enc, outW, outH, v.Index, has, filepath.Join(stats, strconv.Itoa(t.n)), afterEncode)
		w.removeProbe(t.name)
		return r, err
	}
	probe := func(ctx context.Context, value int, _ bool) ([]ProbeResult, error) {
		ov.Rate = probeRate(q.Mode, value, heaviest)
		if measured[value] == nil {
			measured[value] = map[int64]ProbeResult{}
		}
		var tasks []task
		for _, win := range q.Windows {
			if _, ok := measured[value][win.StartMs]; ok {
				continue
			}
			name := probeName(src, j.ID, n)
			n++
			tasks = append(tasks, task{win, name, n})
		}
		done := func(t task, r ProbeResult) {
			encoded++
			w.setPhasePct(j.ID, PhaseProbe, encoded*100/max(planned, 1))
			measured[value][t.win.StartMs] = r
		}
		// the first probe encode of the job alone: the crop it shows is
		// in the encodes of all the others
		if len(tasks) > 0 && !cropKnown {
			r, err := runOne(ctx, tasks[0], ov, func() error { return cropFrom(ctx, tasks[0].name) })
			if err != nil {
				return nil, err
			}
			done(tasks[0], r)
			tasks = tasks[1:]
		}
		err := eachWindow(par, len(tasks), func(i int) (ProbeResult, error) {
			return runOne(ctx, tasks[i], ov, func() error { return nil })
		}, func(i int, r ProbeResult) { done(tasks[i], r) })
		if err != nil {
			return nil, err
		}
		var out []ProbeResult
		for _, win := range q.Windows {
			out = append(out, measured[value][win.StartMs])
		}
		return out, nil
	}
	var inWindows int64
	for _, win := range q.All {
		inWindows += win.Bytes
	}
	rest := max(max(size-inWindows, 0)-d.AudioSaving, 0)
	judgeSize := func(probes []ProbeResult) (int64, bool) {
		est := EstimateBytes(q.All, probes, rest)
		return est, worthProbed(est, rest, inWindows, size, minSavingPct, manual)
	}
	trace := func(r SearchRound) {
		w.Log.Info("optimize: probe round", "job", j.ID, "value", r.Value, "quality", r.Quality, "size", r.Size,
			"worstAt", r.Worst.W.StartMs/1000, "worstKind", r.Worst.W.Kind,
			"ssim", fmt.Sprintf("%.4f", r.Worst.Score.SSIM), "p5", fmt.Sprintf("%.4f", r.Worst.Score.SSIMP5), "lift", fmt.Sprintf("%.4f", r.Worst.Score.Lift),
			"grewPct", r.Worst.Bytes*100/max(r.Worst.W.Bytes, 1)-100, "est", r.Est, "estPct", r.Est*100/max(size, 1), "windows", windowsLine(r.Probes))
	}
	q.Choice, err = Search(ctx, q.Mode, j.Params.Quality, probe, judgeSize, trace)
	if err != nil {
		var jf *jobFailure
		if errors.As(err, &jf) && jf.reason == reasonMeasure {
			w.Log.Error("optimize: BROKEN QUALITY MEASUREMENT, the job fails instead of a skip; fix the probes, then retry it",
				"job", j.ID, "file", src, "encoder", encoderKey(enc), "err", err)
		}
		return q, err
	}
	// a search that ended early is done all the same
	w.setPhasePct(j.ID, PhaseProbe, 100)
	q.Rate = probeRate(q.Mode, q.Choice.Value, heaviest)
	q.CropRight, q.CropBottom = ov.CropRight, ov.CropBottom
	q.Report = Report(j.Params.Quality, q.Mode, q.Choice.Value, q.Choice.Probes)
	q.Est = EstimateBytes(q.All, q.Choice.Probes, rest)
	q.Report.CropRight, q.Report.CropBottom, q.Report.SrcVideoBytes, q.Report.RestAfter = q.CropRight, q.CropBottom, inWindows, rest
	q.Report.Encoder = encoderKey(enc)
	q.Report.LiftRefs, q.Report.BestRefs, q.Report.ProbeWindows = q.Choice.LiftRefs, q.Choice.BestRefs, q.Windows
	if q.Mode == media.RateVBR {
		q.Report.MaxRate = q.Rate.MaxRate
	}
	w.Log.Info("optimize: probed", "job", j.ID, "mode", q.Mode, "value", q.Choice.Value, "ok", q.Choice.OK, "why", q.Choice.Why,
		"windows", len(q.Windows), "rounds", q.Choice.Rounds, "liftRefs", len(q.Choice.LiftRefs), "ssim", q.Report.SSIM, "worst", q.Report.WorstSSIM,
		"est", q.Est, "crop", fmt.Sprintf("%d,%d", q.CropRight, q.CropBottom), "took", time.Since(started).Round(time.Second))
	return q, nil
}

// eachWindow runs do for 0..n-1, par at a time (par <= 1: one after
// another), and hands each result to done in the caller's goroutine, one at
// a time. It ends as one after another would: after a failure no later
// index starts (those already running finish), and the error is that of the
// lowest index that failed, every index before it having run. A cancelled
// context reaches do through its own closure.
func eachWindow[R any](par, n int, do func(i int) (R, error), done func(i int, r R)) error {
	if par <= 1 || n <= 1 {
		for i := range n {
			r, err := do(i)
			if err != nil {
				return err
			}
			done(i, r)
		}
		return nil
	}
	type result struct {
		i   int
		r   R
		err error
	}
	results := make(chan result)
	var mu sync.Mutex
	next, stopAt := 0, n // the next index to start; none from stopAt on
	take := func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		if next >= stopAt {
			return 0, false
		}
		next++
		return next - 1, true
	}
	workers := min(par, n)
	for range workers {
		go func() {
			for {
				i, ok := take()
				if !ok {
					results <- result{i: -1}
					return
				}
				r, err := do(i)
				if err != nil {
					mu.Lock()
					stopAt = min(stopAt, i+1)
					mu.Unlock()
				}
				results <- result{i, r, err}
			}
		}()
	}
	var first error
	firstAt := n
	for left := workers; left > 0; {
		res := <-results
		switch {
		case res.i < 0:
			left--
		case res.err != nil:
			if res.i < firstAt {
				first, firstAt = res.err, res.i
			}
		default:
			done(res.i, res.r)
		}
	}
	return first
}

// plannedProbes is the most probe encodes the search in rate mode mode
// spends on windows: every window in each of its rounds, and the dark ones
// once more in the lift refs' round (probeTime's model of the rounds).
func plannedProbes(mode string, windows []media.QWindow) int {
	rounds := probeRounds
	if mode == media.RateVBR {
		rounds = searchRoundsVBR
	}
	n := rounds * len(windows)
	for _, win := range windows {
		if win.Kind == media.QKindDark {
			n += liftRefRounds
		}
	}
	return n
}

// pictureWindows finds the 10 s windows of the video stream (an ffprobe
// index) of src, dur ms long: all of them with their packet bytes, and the
// ones to measure (PickWindows). The packet sizes come from ffprobe's stdout
// alone (its last line of one number is the start time), the keyframe luma
// from ffmpeg's stderr. A failure is a *jobFailure, reasonProbe. scan (nil:
// none) is told how far the two reads of the file are, in percent: the
// packets the first half, the keyframes the second, each by the media time
// it has reached. The packet times are ffprobe's, which do not count from
// the file's start time startSec (s; a transport stream that starts at
// 600 s), so it is taken off them; the keyframe times are ffmpeg's, which
// already count from it. With par > 1 the two reads run side by side (a
// failure of the packets' stops the other).
func (w *Worker) pictureWindows(ctx context.Context, hold func() bool, src string, stream int, dur int64, startSec float64, par int, scan func(pct int)) (all, windows []media.QWindow, err error) {
	// the two reads side by side (par > 1) say how far each is; scan hears
	// their sum
	packetsAt, lumaAt := scan, scan
	if par > 1 && scan != nil {
		var mu sync.Mutex
		var pk, lu int
		packetsAt = func(pct int) {
			mu.Lock()
			defer mu.Unlock()
			pk = pct
			scan(pk + lu)
		}
		lumaAt = func(pct int) {
			mu.Lock()
			defer mu.Unlock()
			lu = pct - 50
			scan(pk + lu)
		}
	}
	var luma bytes.Buffer
	var lumaOut io.Writer = &luma
	if at := scanHalf(lumaAt, dur, 50, 0); at != nil {
		lumaOut = &timeWriter{out: &luma, at: at, parse: lumaTime}
	}
	var pktErr, lumaErr error
	readPackets := func() {
		all, pktErr = w.packetWindows(ctx, hold, src, stream, dur, scanHalf(packetsAt, dur, 0, startSec))
	}
	lumaCtx, stopLuma := context.WithCancel(ctx)
	defer stopLuma()
	readLuma := func() {
		lumaErr = w.runQ(lumaCtx, hold, w.FFmpeg, media.LumaArgs(src, stream), nil, lumaOut, scanStalls*w.stall)
	}
	if par > 1 {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); readLuma() }()
		readPackets()
		if pktErr != nil {
			stopLuma()
		}
		wg.Wait()
	} else {
		readPackets()
		if pktErr == nil {
			readLuma()
		}
	}
	if pktErr != nil {
		return nil, nil, &jobFailure{reasonProbe, pktErr.Error()}
	}
	if lumaErr != nil {
		tail := luma.Bytes()
		return nil, nil, &jobFailure{reasonProbe, fmt.Sprintf("keyframe luma: %v: %s", lumaErr, tail[max(0, len(tail)-tailBytes):])}
	}
	lumas := media.ParseKeyframeLuma(luma.Bytes())
	windows = media.PickWindows(all, lumas, dur)
	media.MarkDark(all, lumas) // after the pick, which takes all unmarked
	if len(windows) == 0 {
		return nil, nil, &jobFailure{reasonProbe, "no window of the picture to probe"}
	}
	return all, windows, nil
}

// scanHalf tells scan (nil: none, nil back) how far one half of the scan of
// a file of durMs is, from the media time sec its lines reached: base (0 or
// 50) plus up to 50 by (sec - offsetSec) of the duration.
func scanHalf(scan func(pct int), durMs int64, base int, offsetSec float64) func(sec float64) {
	if scan == nil || durMs <= 0 {
		return nil
	}
	return func(sec float64) {
		scan(base + int(min(max((sec-offsetSec)*1000/float64(durMs), 0), 1)*50))
	}
}

// packetWindows is every 10 s window of the video stream (an ffprobe index)
// of path with the bytes of its packets, the file taken to be dur ms long
// (ParseVideoPackets). at (nil: none) is told the time, in seconds, of the
// packets as they are read.
func (w *Worker) packetWindows(ctx context.Context, hold func() bool, path string, stream int, dur int64, at func(sec float64)) ([]media.QWindow, error) {
	var packets bytes.Buffer
	var perr tailBuffer
	var out io.Writer = &packets
	if at != nil {
		out = &timeWriter{out: &packets, at: at, parse: packetTime}
	}
	if err := w.runQ(ctx, hold, w.FFprobe, media.PacketArgs(path, stream), out, &perr, scanStalls*w.stall); err != nil {
		return nil, fmt.Errorf("packet sizes of %s: %v: %s", filepath.Base(path), err, perr.String())
	}
	return media.ParseVideoPackets(packets.Bytes(), dur), nil
}

// probeWindow encodes the window win of src, read from at ms (seekMs, by
// its start), into name as the encode would (ov, enc), then, once the
// encode is there, runs afterEncode (the crop is read from the first one),
// counts its video bytes and measures it against the source from the same
// point, cropped to outW x outH. The logs go to stats, removed after. The
// encode stands still while encHold says so, the rest while hold does.
func (w *Worker) probeWindow(ctx context.Context, encHold, hold func() bool, src, name string, win media.QWindow, at int64, ov media.OptimizeVideo,
	enc media.OptimizeEncoder, outW, outH, stream int, has qFilters, stats string, afterEncode func() error) (ProbeResult, error) {
	args, err := media.OptimizeWindowArgs(src, name, at, win.DurMs, ov, enc)
	if err != nil {
		return ProbeResult{}, err
	}
	var stderr tailBuffer
	release, err := w.probeSlot(ctx)
	if err != nil {
		return ProbeResult{}, err
	}
	err = w.runQ(ctx, encHold, w.FFmpeg, args, nil, &stderr, w.stall)
	release()
	if err != nil {
		return ProbeResult{}, fmt.Errorf("probe encode at %d ms: %v: %s", at, err, stderr.String())
	}
	if err := afterEncode(); err != nil {
		return ProbeResult{}, err
	}
	b, frames, err := w.videoBytes(ctx, hold, name)
	if err != nil {
		return ProbeResult{}, err
	}
	score, err := w.measure(ctx, hold, media.MeasureSpec{Ref: src, RefStartMs: at, DurMs: win.DurMs, RefStream: stream,
		Dist: name, DistStream: 0, OutW: outW, OutH: outH, Downscale: outH < ov.Src.Height,
		Lift: win.Kind == media.QKindDark, XPSNR: has.xpsnr, VMAF: has.vmaf, StatsDir: stats})
	if err != nil {
		return ProbeResult{}, fmt.Errorf("probe measure at %d ms: %w", win.StartMs, err)
	}
	if err := checkFrames(win, frames, score); err != nil {
		return ProbeResult{}, err
	}
	return ProbeResult{W: win, Bytes: b, Score: score}, nil
}

// checkFrames is the frame count check of a probe of the window win: the
// probe encode (encoded frames) must hold the source's frames of the window
// (win.Frames, its packets; not checked when 0) and the measurement must
// have compared that many (score.Frames: the ssim filter goes on to the end
// of the longer input). One frame either way is a window's edge, more is a
// probe that did not encode the window it was asked for, or a measurement
// that paired the wrong frames: its figures mean nothing, and the job fails
// (reasonMeasure) instead of judging the file by them.
func checkFrames(win media.QWindow, encoded int, score media.QScore) error {
	off := func(a, b int) bool { return a-b > 1 || b-a > 1 }
	switch {
	case win.Frames > 0 && off(encoded, win.Frames):
		return &jobFailure{reasonMeasure, fmt.Sprintf("broken measurement: the probe encode of the window at %d s holds %d frames, the source's window %d",
			win.StartMs/1000, encoded, win.Frames)}
	case off(score.Frames, encoded):
		return &jobFailure{reasonMeasure, fmt.Sprintf("broken measurement: %d frames compared in the window at %d s, the probe encode holds %d",
			score.Frames, win.StartMs/1000, encoded)}
	}
	return nil
}

// measure runs the measurement of m (MeasureArgs) and reads its logs. The
// SSIM run must succeed; a lift or VMAF run that fails leaves that figure
// unmeasured (0: a dark window then fails its lift floor).
func (w *Worker) measure(ctx context.Context, hold func() bool, m media.MeasureSpec) (media.QScore, error) {
	if err := os.MkdirAll(m.StatsDir, 0o755); err != nil {
		return media.QScore{}, err
	}
	defer os.RemoveAll(m.StatsDir)
	kinds := []string{media.MeasureSSIMLog}
	if m.Lift {
		kinds = append(kinds, media.MeasureLiftLog)
	}
	if m.VMAF {
		kinds = append(kinds, media.MeasureVMAFLog)
	}
	ok := map[string]bool{}
	for i, args := range media.MeasureArgs(m) {
		var stderr tailBuffer
		err := w.runQ(ctx, hold, w.FFmpeg, append([]string{"-loglevel", "error", "-nostats"}, args...), nil, &stderr, w.stall)
		if ctx.Err() != nil {
			return media.QScore{}, ctx.Err()
		}
		if err != nil {
			if i == 0 {
				return media.QScore{}, fmt.Errorf("ffmpeg: %v: %s", err, stderr.String())
			}
			w.Log.Info("optimize: a measurement run failed, its figure is not measured", "log", kinds[i], "err", err, "stderr", stderr.String())
			continue
		}
		ok[kinds[i]] = true
	}
	read := func(name string) []byte {
		if !ok[name] && name != media.MeasureXPSNRLog {
			return nil
		}
		b, _ := os.ReadFile(filepath.Join(m.StatsDir, name))
		return b
	}
	ssim, lift, xpsnr, vmaf := read(media.MeasureSSIMLog), read(media.MeasureLiftLog), read(media.MeasureXPSNRLog), read(media.MeasureVMAFLog)
	s, err := media.ParseScores(ssim, lift, xpsnr, vmaf)
	if err != nil && lift != nil {
		// a lift log that cannot be read is a lift not measured
		s, err = media.ParseScores(ssim, nil, xpsnr, vmaf)
	}
	return s, err
}

// decodedSize is the size of the first decoded frame of the stream (an
// ffprobe stream specifier) of path: what a player shows, the encoder's
// padding included unless the stream says to crop it.
func (w *Worker) decodedSize(ctx context.Context, hold func() bool, path, stream string) (width, height int, err error) {
	opts, in, err := media.InputArgs(path)
	if err != nil {
		return 0, 0, err
	}
	args := append([]string{"-v", "error"}, opts...)
	args = append(args, "-select_streams", stream, "-read_intervals", "%+#1", "-show_entries", "frame=width,height", "-of", "csv=p=0", in)
	var out bytes.Buffer
	var stderr tailBuffer
	if err := w.runQ(ctx, hold, w.FFprobe, args, &out, &stderr, w.stall); err != nil {
		return 0, 0, fmt.Errorf("ffprobe %s: %v: %s", filepath.Base(path), err, stderr.String())
	}
	for _, line := range strings.Split(out.String(), "\n") {
		f := strings.Split(strings.TrimSpace(line), ",")
		if len(f) < 2 {
			continue
		}
		a, e1 := strconv.Atoi(f[0])
		b, e2 := strconv.Atoi(f[1])
		if e1 == nil && e2 == nil && a > 0 && b > 0 {
			return a, b, nil
		}
	}
	return 0, 0, fmt.Errorf("ffprobe %s: no decoded frame size in %q", filepath.Base(path), out.String())
}

// videoBytes is the sum of the sizes of the video packets of the probe
// encode path: the window's encode without the container around it, as the
// source's window is counted; frames is the number of the packets.
func (w *Worker) videoBytes(ctx context.Context, hold func() bool, path string) (sum int64, frames int, err error) {
	opts, in, err := media.InputArgs(path)
	if err != nil {
		return 0, 0, err
	}
	args := append([]string{"-v", "error"}, opts...)
	args = append(args, "-select_streams", "v:0", "-show_entries", "packet=size", "-of", "csv=p=0", in)
	var out bytes.Buffer
	var stderr tailBuffer
	if err := w.runQ(ctx, hold, w.FFprobe, args, &out, &stderr, w.stall); err != nil {
		return 0, 0, fmt.Errorf("ffprobe %s: %v: %s", filepath.Base(path), err, stderr.String())
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if n, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(line), ","), 10, 64); err == nil && n > 0 {
			sum += n
			frames++
		}
	}
	if sum <= 0 {
		return 0, 0, fmt.Errorf("ffprobe %s: no video packet", filepath.Base(path))
	}
	return sum, frames, nil
}

// qFilters: which of the filters that only add a figure the ffmpeg has.
type qFilters struct{ xpsnr, vmaf bool }

// filters asks the ffmpeg for them, once.
func (w *Worker) filters(ctx context.Context) qFilters {
	w.hasMu.Lock()
	defer w.hasMu.Unlock()
	if w.hasKnown {
		return w.has
	}
	var out bytes.Buffer
	if err := w.runQ(ctx, func() bool { return false }, w.FFmpeg, []string{"-hide_banner", "-filters"}, &out, io.Discard, w.stall); err != nil {
		return qFilters{} // asked again next time
	}
	w.has = qFilters{xpsnr: media.HasFilter(out.Bytes(), "xpsnr"), vmaf: media.HasFilter(out.Bytes(), "libvmaf")}
	w.hasKnown = true
	return w.has
}

// runQ runs one command of the probes: at the lowest priority, held stopped
// while hold says so, killed once it has run for limit.
func (w *Worker) runQ(ctx context.Context, hold func() bool, name string, args []string, stdout, stderr io.Writer, limit time.Duration) error {
	cmd := w.Command(ctx, name, args...)
	media.LowPriority(cmd)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return media.RunYieldingLimit(cmd, hold, w.poll, limit)
}
