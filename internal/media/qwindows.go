package media

import (
	"bytes"
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
)

// The stretches of a video the quality search encodes and scores are
// windows of qWindowMs. A file is probed on a few of them: the qMaxHeavy
// heaviest by packet bytes, up to qMaxDark of the darkest by keyframe luma
// and one of the middling ones. The chosen ones are at least qMinGapMs
// apart (the heavy and the dark among themselves), and none lies in the
// first or last qEdgePercent of the file (titles, credits, logos). A dark
// one does not lie in the last qCreditsPercent either: end credits are dark,
// and on the AMD box (2026-12-16) a dark pick at 95 % of a series episode
// was its credits, SSIM .9999, a probe spent on nothing.
const (
	qWindowMs       int64 = 10_000
	qMinGapMs       int64 = 60_000
	qMaxHeavy             = 3
	qMaxDark              = 2
	qEdgePercent    int64 = 3
	qCreditsPercent int64 = 8

	// A window is dark when its keyframes average below qDarkMeanBelow and
	// none is below qDarkMinAbove (8-bit scale): a window with a black
	// frame in it, a fade or a cut, says nothing about dark picture.
	qDarkMeanBelow = 50.0
	qDarkMinAbove  = 18.0
)

// The kinds of a probe window (QWindow.Kind).
const (
	QKindHeavy  = "heavy"
	QKindDark   = "dark"
	QKindNormal = "normal"
)

// QWindow is one stretch of a video: StartMs and DurMs place it, Bytes is
// the sum of the sizes of the video packets in it. Kind says why PickWindows
// chose it (empty before; MarkDark marks the dark ones of all) and Luma is the mean luma of its keyframes on the
// 8-bit scale, 0 when none was measured. Frames is the number of its video
// packets, the frames a probe encode of it must hold (0: not counted, a
// window of a report written before). The optimizer keeps the windows its
// probes measured in a job's quality report, hence the JSON names.
type QWindow struct {
	StartMs int64   `json:"startMs"`
	DurMs   int64   `json:"durMs"`
	Bytes   int64   `json:"bytes"`
	Frames  int     `json:"frames,omitempty"`
	Kind    string  `json:"kind,omitempty"`
	Luma    float64 `json:"luma,omitempty"`
}

// LumaStat is the luma (YAVG, 8-bit scale) of the keyframes of one window:
// their mean and the darkest of them.
type LumaStat struct{ Mean, Min float64 }

// qInput is the input options and operand of in for a probe command. The
// caller has already refused a bad input (InputArgs failed there too), so
// one that slipped through reads /dev/null and the command fails, never a
// command without its input.
func qInput(in string) (opts []string, operand string) {
	opts, operand, err := InputArgs(in)
	if err != nil {
		opts, operand, _ = InputArgs("/dev/null")
	}
	return opts, operand
}

// PacketArgs are the ffprobe arguments (without the binary name) that list
// the pts_time, dts_time and size of every packet of the stream with the
// ffprobe index stream, and the start time of the file, as the CSV
// ParseVideoPackets reads. The index is absolute: the main video stream need
// not be the first video stream (a cover picture may precede it).
func PacketArgs(in string, stream int) []string {
	opts, operand := qInput(in)
	a := append([]string{"-v", "error"}, opts...)
	return append(a, "-select_streams", strconv.Itoa(stream),
		"-show_entries", "packet=pts_time,dts_time,size:format=start_time", "-of", "csv=p=0", operand)
}

// LumaArgs are the ffmpeg arguments (without the binary name) that decode
// only the keyframes of the stream with the ffprobe index stream, shrink
// them and print the mean luma of each to stderr, which ParseKeyframeLuma
// reads. The picture is brought to 8 bits first, so YAVG is on the 0-255
// scale whatever the source's depth.
func LumaArgs(in string, stream int) []string {
	opts, operand := qInput(in)
	a := append([]string{"-hide_banner", "-nostdin", "-skip_frame", "nokey"}, opts...)
	return append(a, "-i", operand, "-map", "0:"+strconv.Itoa(stream),
		"-vf", "scale=160:-2,format=yuv420p,signalstats,metadata=print:key=lavfi.signalstats.YAVG",
		"-f", "null", "-")
}

// ptsWindow is the index of the window that time sec (seconds, as ffprobe
// prints it) falls in. A time before the start (a reordered frame) is in the
// first; ok is false for a time that is not a number.
func ptsWindow(sec float64) (idx int64, ok bool) {
	if math.IsNaN(sec) || math.IsInf(sec, 0) || sec > 1e9 {
		return 0, false
	}
	return max(int64(sec*1000), 0) / qWindowMs, true
}

// finiteFloat parses a number that is not NaN or infinite; false for "N/A"
// and the like.
func finiteFloat(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// ParseVideoPackets adds up the sizes of the packets ffprobe printed (see
// PacketArgs) per window of the file of duration durMs, and counts them
// (Frames). A packet line is
// "pts_time,dts_time,size," (the comma at the end is ffprobe's own); a packet
// without a pts takes its dts, and one with neither is skipped. The one line
// of a single number is the start time of the file: ffmpeg's -ss and the
// luma times count from it, ffprobe's packet times do not, so it is taken off
// every packet time (a file that starts at 600 s is not 600 s late). With
// no such line the start is 0.
//
// It returns every whole window in order, one of no packets too, so the
// index in the list is StartMs/10 s. The packets in the partial window at the
// end are dropped, a line that is not a packet is skipped. A file shorter
// than a window is one window of its whole length.
func ParseVideoPackets(csv []byte, durMs int64) []QWindow {
	if durMs <= 0 {
		return nil
	}
	n := max(durMs/qWindowMs, 1)
	out := make([]QWindow, n)
	for i := range out {
		out[i] = QWindow{StartMs: int64(i) * qWindowMs, DurMs: qWindowMs}
	}
	if durMs < qWindowMs {
		out[0].DurMs = durMs
	}
	type packet struct {
		sec  float64
		size int64
	}
	var packets []packet
	start := 0.0
	for _, line := range strings.Split(string(csv), "\n") {
		f := strings.Split(strings.TrimRight(strings.TrimSpace(line), ","), ",")
		if len(f) == 1 {
			if v, ok := finiteFloat(f[0]); ok {
				start = v
			}
			continue
		}
		if len(f) < 3 {
			continue
		}
		sec, ok := finiteFloat(f[0])
		if !ok {
			sec, ok = finiteFloat(f[1])
		}
		size, err := strconv.ParseInt(strings.TrimSpace(f[2]), 10, 64)
		if ok && err == nil && size >= 0 {
			packets = append(packets, packet{sec, size})
		}
	}
	for _, p := range packets {
		if i, ok := ptsWindow(p.sec - start); ok && i < n {
			out[i].Bytes += p.size
			out[i].Frames++
		}
	}
	return out
}

// metaValue is the text after key in line up to the next blank, or false
// when line has no key.
func metaValue(line, key string) (string, bool) {
	i := strings.Index(line, key)
	if i < 0 {
		return "", false
	}
	v := line[i+len(key):]
	if j := strings.IndexAny(v, " \t"); j >= 0 {
		v = v[:j]
	}
	return v, true
}

// ParseKeyframeLuma reads the stderr of the LumaArgs command: each
// "lavfi.signalstats.YAVG=" line belongs to the "pts_time:" of the frame line
// before it. It returns, per window index (time / 10 s), the mean and the
// minimum of the YAVG of that window's keyframes; a window without one is
// not in the map.
func ParseKeyframeLuma(stderr []byte) map[int64]LumaStat {
	type acc struct {
		sum, min float64
		n        int
	}
	by := map[int64]*acc{}
	var win int64
	have := false
	// ffmpeg's progress line ends in a carriage return, so a metadata line
	// may follow one on the same line.
	for _, raw := range bytes.FieldsFunc(stderr, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line := string(raw)
		if v, ok := metaValue(line, "pts_time:"); ok {
			sec, err := strconv.ParseFloat(v, 64)
			win, have = 0, false
			if err == nil {
				win, have = ptsWindow(sec)
			}
			continue
		}
		v, ok := metaValue(line, "lavfi.signalstats.YAVG=")
		if !ok || !have {
			continue
		}
		have = false
		y, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(y) || math.IsInf(y, 0) {
			continue
		}
		a := by[win]
		if a == nil {
			a = &acc{min: y}
			by[win] = a
		}
		a.sum += y
		a.min = math.Min(a.min, y)
		a.n++
	}
	out := make(map[int64]LumaStat, len(by))
	for i, a := range by {
		out[i] = LumaStat{Mean: a.sum / float64(a.n), Min: a.min}
	}
	return out
}

// PickWindows chooses the windows a file of duration durMs is probed on from
// all (ParseVideoPackets's) and luma (ParseKeyframeLuma's, may be nil): up to
// three heaviest by bytes, up to two darkest (mean luma below 50 with no
// keyframe at or under 18) and the middle one by bytes of the rest. Windows
// in the first or last 3 % of the file or without packets are left out, dark
// ones in the last 8 % (the end credits) too, and a
// heavy or dark window is at least 60 s from the ones chosen before it. A file
// too short for that still gets a window, at least one whenever there is
// any. The result is in time order, each with its Kind, and its Luma where
// one was measured.
func PickWindows(all []QWindow, luma map[int64]LumaStat, durMs int64) []QWindow {
	if len(all) == 0 {
		return nil
	}
	pool := qCandidates(all, durMs)
	var picked []QWindow
	far := func(w QWindow) bool {
		return !slices.ContainsFunc(picked, func(p QWindow) bool {
			return max(p.StartMs-w.StartMs, w.StartMs-p.StartMs) < qMinGapMs
		})
	}
	take := func(ws []QWindow, kind string, limit int) {
		n := 0
		for _, w := range ws {
			if n < limit && far(w) {
				w.Kind = kind
				picked = append(picked, w)
				n++
			}
		}
	}

	heavy := slices.Clone(pool)
	slices.SortFunc(heavy, func(a, b QWindow) int {
		if a.Bytes != b.Bytes {
			return cmp.Compare(b.Bytes, a.Bytes)
		}
		return cmp.Compare(a.StartMs, b.StartMs)
	})
	take(heavy, QKindHeavy, qMaxHeavy)

	var dark []QWindow
	credits := durMs - durMs*qCreditsPercent/100
	for _, w := range pool {
		if w.StartMs+w.DurMs > credits {
			continue
		}
		if s, ok := luma[w.StartMs/qWindowMs]; ok && s.Mean < qDarkMeanBelow && s.Min > qDarkMinAbove {
			dark = append(dark, w)
		}
	}
	slices.SortFunc(dark, func(a, b QWindow) int {
		ma, mb := luma[a.StartMs/qWindowMs].Mean, luma[b.StartMs/qWindowMs].Mean
		if ma != mb {
			return cmp.Compare(ma, mb)
		}
		return cmp.Compare(a.StartMs, b.StartMs)
	})
	take(dark, QKindDark, qMaxDark)

	// The middle of what is left by bytes: the upper one when the count is even.
	rest := slices.DeleteFunc(slices.Clone(pool), func(w QWindow) bool {
		return slices.ContainsFunc(picked, func(p QWindow) bool { return p.StartMs == w.StartMs })
	})
	slices.SortFunc(rest, func(a, b QWindow) int {
		if a.Bytes != b.Bytes {
			return cmp.Compare(a.Bytes, b.Bytes)
		}
		return cmp.Compare(a.StartMs, b.StartMs)
	})
	if len(rest) > 0 {
		w := rest[len(rest)/2]
		w.Kind = QKindNormal
		picked = append(picked, w)
	}

	if len(picked) == 0 { // not one window with a packet in it
		w := all[len(all)/2]
		w.Kind = QKindNormal
		picked = append(picked, w)
	}
	for i := range picked {
		if s, ok := luma[picked[i].StartMs/qWindowMs]; ok {
			picked[i].Luma = s.Mean
		}
	}
	slices.SortFunc(picked, func(a, b QWindow) int { return cmp.Compare(a.StartMs, b.StartMs) })
	return picked
}

// MarkDark gives every window of all whose keyframes luma (ParseKeyframeLuma's)
// finds dark, as PickWindows judges a dark window, the Kind QKindDark; the
// others keep theirs. It says how much of a film is dark picture, which the
// dark probes speak for (optimize.EstimateBytes).
func MarkDark(all []QWindow, luma map[int64]LumaStat) {
	for i := range all {
		if s, ok := luma[all[i].StartMs/qWindowMs]; ok && s.Mean < qDarkMeanBelow && s.Min > qDarkMinAbove {
			all[i].Kind = QKindDark
		}
	}
}

// qCandidates are the windows PickWindows may choose from: those with
// packets that lie outside the first and last qEdgePercent of the file, or,
// when a short file leaves none, all that have packets.
func qCandidates(all []QWindow, durMs int64) []QWindow {
	edge := durMs * qEdgePercent / 100
	var inner, withBytes []QWindow
	for _, w := range all {
		if w.Bytes <= 0 {
			continue
		}
		withBytes = append(withBytes, w)
		if w.StartMs >= edge && w.StartMs+w.DurMs <= durMs-edge {
			inner = append(inner, w)
		}
	}
	if len(inner) > 0 {
		return inner
	}
	return withBytes
}
