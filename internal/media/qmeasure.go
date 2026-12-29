package media

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The names of the stats files a measurement writes in MeasureSpec.StatsDir,
// the logs ParseScores reads.
const (
	MeasureSSIMLog  = "ssim.log"
	MeasureLiftLog  = "lift.log"
	MeasureXPSNRLog = "xpsnr.log"
	MeasureVMAFLog  = "vmaf.json"
)

const (
	// Both inputs are given the same timestamps by frame number (42 ms
	// apart, a figure that only has to be the same on both sides), so the
	// filters pair frame n with frame n whatever each file's own clock says.
	qFrameClock = "settb=1/1000,setpts=N*42"
	// 8-bit 4:2:0 on both sides: ssim and xpsnr want the same pixel format
	// on their two inputs, and 8-bit is what the thresholds were measured on.
	qCommonFormat = "format=yuv420p"
	// The shadow lift: the luma raised by gamma 0.5 on both inputs, so SSIM
	// weighs the dark picture that plain SSIM hardly sees.
	qLiftFilter = "lutyuv=y=gammaval(0.5)"
)

// QScore is how much a probe encode looks like its source over one window:
// SSIM is the mean over the frames and SSIMP5 the 5th-percentile frame (the
// bad stretch a mean hides), both on the 0-1 scale. Lift is the mean luma
// SSIM after the shadows are lifted on both (0 when not measured). XPSNR (dB)
// and VMAF are recorded, they gate nothing; 0 means not measured. Frames is
// the number of frames compared.
type QScore struct {
	SSIM, SSIMP5, Lift, XPSNR, VMAF float64
	Frames                          int
}

// MeasureSpec says what MeasureArgs compares. Ref is the source and Dist the
// probe encode, each read from its StartMs for DurMs (the probe encode
// normally from 0), the video stream with the ffprobe index RefStream /
// DistStream. The encode is cropped to OutW x OutH, its declared size, and
// the source is scaled to that size when Downscale is set (it is left alone
// otherwise, a source of any other size is a mismatch to see). Lift adds the
// shadow-lifted SSIM, XPSNR adds xpsnr and VMAF libvmaf (the caller says the
// ffmpeg has them, see HasFilter: ffmpeg 6.1 has no xpsnr). The stats files
// go to StatsDir.
type MeasureSpec struct {
	Ref               string
	RefStartMs, DurMs int64
	RefStream         int
	Dist              string
	DistStartMs       int64
	DistStream        int
	OutW, OutH        int
	Downscale, Lift   bool
	XPSNR, VMAF       bool
	StatsDir          string
}

// MeasureArgs returns the ffmpeg arguments (without the binary name) of the
// runs that measure m, one list per run, to be run one after another; the
// stats files they write are what ParseScores reads. The first run writes
// the SSIM log and, when m.XPSNR is set, the XPSNR log. The lift log has a run of its own, there only
// when m.Lift is set, and the VMAF log a run of its own after it, there only
// when m.VMAF is set (so the VMAF run is the last one when it is there).
// No run has more than two comparing filters: ffmpeg 7.1 refused a graph
// with three ("Error linking filters"), and a run that fails (libvmaf
// without its model) must not take the logs of the others with it; the
// caller treats a failed lift or VMAF run as that figure not measured, the
// SSIM run as a failed measurement. Every graph output has its own label and
// is mapped to "-f null -", a graph with unlabeled outputs failed on 7.1 too.
func MeasureArgs(m MeasureSpec) [][]string {
	first := []qCheck{{filter: "ssim", file: MeasureSSIMLog, opt: "stats_file"}}
	if m.XPSNR {
		first = append(first, qCheck{filter: "xpsnr", ref: true, file: MeasureXPSNRLog, opt: "stats_file"})
	}
	runs := [][]string{measureRun(m, m.refChain(), m.distChain(), first)}
	if m.Lift {
		lift := "," + qLiftFilter
		runs = append(runs, measureRun(m, m.refChain()+lift, m.distChain()+lift, []qCheck{
			{filter: "ssim", file: MeasureLiftLog, opt: "stats_file"},
		}))
	}
	if m.VMAF {
		runs = append(runs, measureRun(m, m.refChain(), m.distChain(), []qCheck{
			{filter: "libvmaf", file: MeasureVMAFLog, opt: "log_path", more: ":log_fmt=json"},
		}))
	}
	return runs
}

// A qCheck is one comparing filter of a run: ref says it takes the source
// first (xpsnr), file is the stats file it writes in StatsDir, by the option
// opt, and more is the rest of its options (":name=value").
type qCheck struct {
	filter, file, opt, more string
	ref                     bool
}

// measureRun is one ffmpeg run: the two inputs, a graph that gives each
// check its own copy of the two prepared pictures, and each check's output
// mapped to the null muxer. ssim and libvmaf take the encode first and the
// source second, xpsnr the other way round.
func measureRun(m MeasureSpec, refChain, distChain string, checks []qCheck) []string {
	a := []string{"-hide_banner", "-nostdin"}
	a = append(a, measureInput(m.Ref, m.RefStartMs, m.DurMs)...)
	a = append(a, measureInput(m.Dist, m.DistStartMs, m.DurMs)...)

	n := len(checks)
	var refOut, distOut string
	for i := range checks {
		refOut += fmt.Sprintf("[r%d]", i)
		distOut += fmt.Sprintf("[d%d]", i)
	}
	ref := fmt.Sprintf("[0:%d]%s", m.RefStream, refChain)
	dist := fmt.Sprintf("[1:%d]%s", m.DistStream, distChain)
	if n > 1 {
		ref += fmt.Sprintf(",split=%d%s", n, refOut)
		dist += fmt.Sprintf(",split=%d%s", n, distOut)
	} else {
		ref += "[r0]"
		dist += "[d0]"
	}
	graph := []string{ref, dist}
	var maps []string
	for i, c := range checks {
		pair := fmt.Sprintf("[d%d][r%d]", i, i)
		if c.ref {
			pair = fmt.Sprintf("[r%d][d%d]", i, i)
		}
		path := filterPath(filepath.Join(m.StatsDir, c.file))
		graph = append(graph, fmt.Sprintf("%s%s=%s=%s%s[o%d]", pair, c.filter, c.opt, path, c.more, i))
		maps = append(maps, "-map", fmt.Sprintf("[o%d]", i), "-f", "null", "-")
	}
	a = append(a, "-filter_complex", strings.Join(graph, ";"))
	return append(a, maps...)
}

// measureInput is the input of a measurement: no audio, subtitles or data
// from it, the window from start for dur (all of it when dur is not set).
// The input goes through the same check as every probe command.
func measureInput(in string, startMs, durMs int64) []string {
	opts, operand := qInput(in)
	a := []string{"-an", "-sn", "-dn", "-ss", msSeconds(startMs)}
	if durMs > 0 {
		a = append(a, "-t", msSeconds(durMs))
	}
	a = append(a, opts...)
	return append(a, "-i", operand)
}

// refChain prepares the source: the clock by frame number, scaled to the
// declared size on a downscale, in the common pixel format.
func (m MeasureSpec) refChain() string {
	c := qFrameClock
	if m.Downscale && m.OutW > 0 && m.OutH > 0 {
		c += fmt.Sprintf(",scale=%d:%d:flags=bicubic", m.OutW, m.OutH)
	}
	return c + "," + qCommonFormat
}

// distChain prepares the encode: cut to its declared size (a coded size
// padded past it is not part of the picture), the clock by frame number and
// the common pixel format.
func (m MeasureSpec) distChain() string {
	c := ""
	if m.OutW > 0 && m.OutH > 0 {
		c = fmt.Sprintf("crop=%d:%d:0:0,", m.OutW, m.OutH)
	}
	return c + qFrameClock + "," + qCommonFormat
}

// filterPath escapes a path to go in a filter option inside a graph given to
// -filter_complex. The two levels of ffmpeg's filtergraph escaping apply: in
// the option value \ ' and : are special, in the graph \ ' [ ] , and ; are.
func filterPath(p string) string {
	p = strings.NewReplacer(`\`, `\\`, `'`, `\'`, `:`, `\:`).Replace(p)
	return strings.NewReplacer(`\`, `\\`, `'`, `\'`, `[`, `\[`, `]`, `\]`, `,`, `\,`, `;`, `\;`).Replace(p)
}

// ssimLine reads the numbers from one line of an ssim stats file, "n:1
// Y:0.991234 U:0.995 V:0.996 All:0.992345 (21.12)". ok is false for a line
// that is not one or has no finite All; hasY says Y is there and finite.
func ssimLine(line string) (y, all float64, hasY, ok bool) {
	var hasAll bool
	for _, f := range strings.Fields(line) {
		if v, found := strings.CutPrefix(f, "Y:"); found {
			y, hasY = finiteFloat(v)
		} else if v, found := strings.CutPrefix(f, "All:"); found {
			all, hasAll = finiteFloat(v)
		}
	}
	return y, all, hasY, hasAll
}

// xpsnrValue is one plane of a line of an xpsnr stats file, "n:    1
// XPSNR y: 40.1234  XPSNR u: 44.0  XPSNR v: 45.0"; a plane without error
// is "inf".
var xpsnrValue = regexp.MustCompile(`XPSNR\s+([yuv]):\s*(\S+)`)

// ParseScores reads the stats files of a measurement into a QScore. The SSIM
// log is required: a log with no frame in it is an error (the run failed or
// compared nothing). The others are optional and 0 when empty: liftLog is
// there when the lift was measured and gives the mean luma SSIM, xpsnrLog
// gives the lowest of the planes' mean XPSNR (the figure the XPSNR authors
// suggest; frames without error, "inf", are left out) and vmafLog is the
// libvmaf JSON, of which the pooled mean is taken. A lift log with text in it
// and no frame is an error too, a lift read as 0 would only fail the floor.
// A log of XPSNR or VMAF that cannot be read gives 0: they gate nothing.
func ParseScores(ssimLog, liftLog, xpsnrLog, vmafLog []byte) (QScore, error) {
	var all []float64
	for _, line := range strings.Split(string(ssimLog), "\n") {
		if _, v, _, ok := ssimLine(line); ok {
			all = append(all, v)
		}
	}
	if len(all) == 0 {
		return QScore{}, errors.New("media: no ssim frame in the log")
	}
	q := QScore{SSIM: mean(all), Frames: len(all)}
	slices.Sort(all)
	// The nearest-rank percentile: the frame ceil(5 % of n) from the worst.
	q.SSIMP5 = all[max((len(all)*5+99)/100, 1)-1]

	if len(bytes.TrimSpace(liftLog)) > 0 {
		var y []float64
		for _, line := range strings.Split(string(liftLog), "\n") {
			if v, _, hasY, ok := ssimLine(line); ok && hasY {
				y = append(y, v)
			}
		}
		if len(y) == 0 {
			return QScore{}, errors.New("media: no ssim frame in the lift log")
		}
		q.Lift = mean(y)
	}

	q.XPSNR = parseXPSNR(xpsnrLog)
	q.VMAF = parseVMAF(vmafLog)
	return q, nil
}

func mean(v []float64) float64 {
	var s float64
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

// parseXPSNR is the lowest of the planes' mean XPSNR, 0 when no frame has a
// finite value.
func parseXPSNR(log []byte) float64 {
	planes := map[string][]float64{}
	for _, m := range xpsnrValue.FindAllStringSubmatch(string(log), -1) {
		if v, ok := finiteFloat(m[2]); ok {
			planes[m[1]] = append(planes[m[1]], v)
		}
	}
	low := math.Inf(1)
	for _, v := range planes {
		low = min(low, mean(v))
	}
	if math.IsInf(low, 1) {
		return 0
	}
	return low
}

// parseVMAF is the pooled mean of the libvmaf JSON log, 0 when it is not
// there.
func parseVMAF(log []byte) float64 {
	var j struct {
		Pooled struct {
			VMAF struct {
				Mean float64 `json:"mean"`
			} `json:"vmaf"`
		} `json:"pooled_metrics"`
	}
	if json.Unmarshal(log, &j) != nil || math.IsNaN(j.Pooled.VMAF.Mean) || math.IsInf(j.Pooled.VMAF.Mean, 0) {
		return 0
	}
	return j.Pooled.VMAF.Mean
}

// HasFilter reports whether the output of `ffmpeg -filters` lists the filter
// name. A line of the list is "<flags> <name> <inputs>-><outputs>
// <description>", e.g. " T. xpsnr VV->V Calculate ...": the flags are two or
// three characters of "TSC." (ffmpeg 7 prints three, 8 and later two), the
// name is the second field.
func HasFilter(ffmpegFilters []byte, name string) bool {
	for _, line := range strings.Split(string(ffmpegFilters), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[1] == name && strings.Contains(f[2], "->") &&
			len(f[0]) >= 2 && len(f[0]) <= 3 && strings.Trim(f[0], "TSC.") == "" {
			return true
		}
	}
	return false
}
