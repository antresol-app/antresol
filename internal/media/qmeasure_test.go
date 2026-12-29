package media

import (
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func measureSpec() MeasureSpec {
	return MeasureSpec{
		Ref: "/m/src.mkv", RefStartMs: 123_000, DurMs: 10_000, RefStream: 0,
		Dist: "/w/probe.mkv", DistStartMs: 0, DistStream: 0,
		OutW: 1280, OutH: 720, XPSNR: true, StatsDir: "/w/stats",
	}
}

// graphOf is the -filter_complex argument of a run and its filters by output
// label.
func graphOf(t *testing.T, run []string) (graph string, parts []string) {
	t.Helper()
	i := slices.Index(run, "-filter_complex")
	if i < 0 || i+1 >= len(run) {
		t.Fatalf("no -filter_complex in %v", run)
	}
	return run[i+1], splitGraph(run[i+1])
}

// splitGraph cuts a filtergraph at its ";" that are not escaped.
func splitGraph(g string) []string {
	var parts []string
	from := 0
	for i := 0; i < len(g); i++ {
		switch g[i] {
		case '\\':
			i++
		case ';':
			parts = append(parts, g[from:i])
			from = i + 1
		}
	}
	return append(parts, g[from:])
}

// outputsOf is the labels the run maps, each of which must be followed by
// "-f null -".
func outputsOf(t *testing.T, run []string) []string {
	t.Helper()
	var labels []string
	for i := 0; i < len(run); i++ {
		if run[i] != "-map" {
			continue
		}
		if i+4 >= len(run) || strings.Join(run[i+2:i+5], " ") != "-f null -" {
			t.Fatalf("map %q is not followed by -f null -: %v", run[i+1], run)
		}
		labels = append(labels, run[i+1])
	}
	return labels
}

func TestMeasureArgs(t *testing.T) {
	t.Parallel()
	runs := MeasureArgs(measureSpec())
	if len(runs) != 1 {
		t.Fatalf("got %d runs without Lift, want 1", len(runs))
	}
	run := runs[0]
	joined := strings.Join(run, " ")
	if run[0] != "-hide_banner" || run[1] != "-nostdin" {
		t.Errorf("starts with %v", run[:2])
	}
	for _, f := range []string{"-an", "-sn", "-dn"} {
		if strings.Count(joined, f+" ") != 2 {
			t.Errorf("%s is not on both inputs: %s", f, joined)
		}
	}

	// -ss (and -t) come before each -i, with the window of each side.
	var inputs []int
	for i, a := range run {
		if a == "-i" {
			inputs = append(inputs, i)
		}
	}
	if len(inputs) != 2 {
		t.Fatalf("inputs at %v in %s", inputs, joined)
	}
	if run[inputs[0]+1] != "file:/m/src.mkv" || run[inputs[1]+1] != "file:/w/probe.mkv" {
		t.Errorf("inputs: %q %q", run[inputs[0]+1], run[inputs[1]+1])
	}
	for n, want := range [][]string{{"-ss", "123.000", "-t", "10.000"}, {"-ss", "0.000", "-t", "10.000"}} {
		from := 2
		if n == 1 {
			from = inputs[0] + 2
		}
		seg := run[from:inputs[n]]
		for j := 0; j < len(want); j += 2 {
			k := slices.Index(seg, want[j])
			if k < 0 || k+1 >= len(seg) || seg[k+1] != want[j+1] {
				t.Errorf("input %d lacks %s %s before its -i: %v", n, want[j], want[j+1], seg)
			}
		}
		if !slices.Contains(seg, "-protocol_whitelist") {
			t.Errorf("input %d does not go through InputArgs: %v", n, seg)
		}
	}

	graph, parts := graphOf(t, run)
	// Both chains carry the clock by frame number; the encode is cropped to
	// the declared size, the source is not scaled.
	clock := "settb=1/1000,setpts=N*42"
	if !strings.HasPrefix(parts[0], "[0:0]"+clock) {
		t.Errorf("ref chain: %s", parts[0])
	}
	if !strings.HasPrefix(parts[1], "[1:0]crop=1280:720:0:0,"+clock) {
		t.Errorf("dist chain: %s", parts[1])
	}
	if strings.Contains(graph, "scale=") {
		t.Errorf("a source is scaled without Downscale: %s", graph)
	}
	if strings.Count(graph, "format=yuv420p") != 2 {
		t.Errorf("both sides must be brought to one pixel format: %s", graph)
	}

	// ssim and xpsnr, each with its own stats file; the encode first for
	// ssim, the source first for xpsnr.
	if want := "[d0][r0]ssim=stats_file=/w/stats/ssim.log[o0]"; !slices.Contains(parts, want) {
		t.Errorf("no %s in %v", want, parts)
	}
	if want := "[r1][d1]xpsnr=stats_file=/w/stats/xpsnr.log[o1]"; !slices.Contains(parts, want) {
		t.Errorf("no %s in %v", want, parts)
	}
	if strings.Contains(graph, "libvmaf") || strings.Contains(graph, "lutyuv") {
		t.Errorf("unasked vmaf or lift: %s", graph)
	}
	if !strings.Contains(parts[0], "split=2[r0][r1]") || !strings.Contains(parts[1], "split=2[d0][d1]") {
		t.Errorf("each side must be split once per comparison: %v", parts[:2])
	}

	// Every graph output is labeled and mapped to the null muxer.
	if got := outputsOf(t, run); !slices.Equal(got, []string{"[o0]", "[o1]"}) {
		t.Errorf("mapped outputs %v", got)
	}
}

// ffmpeg 6.1 has no xpsnr filter: without XPSNR the first run is ssim alone.
func TestMeasureArgsWithoutXPSNR(t *testing.T) {
	t.Parallel()
	m := measureSpec()
	m.XPSNR = false
	runs := MeasureArgs(m)
	if len(runs) != 1 {
		t.Fatalf("got %d runs, want 1", len(runs))
	}
	graph, parts := graphOf(t, runs[0])
	if strings.Contains(graph, "xpsnr") || strings.Contains(graph, "split") {
		t.Errorf("graph: %s", graph)
	}
	if want := "[d0][r0]ssim=stats_file=/w/stats/ssim.log[o0]"; !slices.Contains(parts, want) {
		t.Errorf("no %s in %v", want, parts)
	}
	if got := outputsOf(t, runs[0]); !slices.Equal(got, []string{"[o0]"}) {
		t.Errorf("mapped outputs %v", got)
	}
}

func TestMeasureArgsDownscale(t *testing.T) {
	t.Parallel()
	m := measureSpec()
	m.Downscale = true
	run := MeasureArgs(m)[0]
	_, parts := graphOf(t, run)
	if !strings.HasPrefix(parts[0], "[0:0]settb=1/1000,setpts=N*42,scale=1280:720:flags=bicubic,") {
		t.Errorf("ref chain: %s", parts[0])
	}
	// The encode is cropped, never scaled.
	if strings.Contains(parts[1], "scale=") || !strings.Contains(parts[1], "crop=1280:720:0:0") {
		t.Errorf("dist chain: %s", parts[1])
	}
}

func TestMeasureArgsLiftAndVMAF(t *testing.T) {
	t.Parallel()
	m := measureSpec()
	m.Lift, m.VMAF = true, true
	m.RefStream, m.DistStream = 2, 1
	runs := MeasureArgs(m)
	if len(runs) != 3 {
		t.Fatalf("got %d runs, want 3: ssim+xpsnr, lift, vmaf", len(runs))
	}

	// Run 1: ssim and xpsnr only, a two-way split; neither the lift nor
	// libvmaf is in it (ffmpeg 7.1 refused a three-way graph, and a libvmaf
	// failure must not lose the ssim and xpsnr logs).
	graph, parts := graphOf(t, runs[0])
	if strings.Contains(graph, "lutyuv") || strings.Contains(graph, "libvmaf") {
		t.Errorf("lift or vmaf in the first run: %s", graph)
	}
	if !strings.HasPrefix(parts[0], "[0:2]") || !strings.HasPrefix(parts[1], "[1:1]") ||
		!strings.Contains(parts[0], "split=2[r0][r1]") || !strings.Contains(parts[1], "split=2[d0][d1]") {
		t.Errorf("streams or split: %v", parts[:2])
	}
	if got := outputsOf(t, runs[0]); !slices.Equal(got, []string{"[o0]", "[o1]"}) {
		t.Errorf("mapped outputs %v", got)
	}

	// Run 2: the lift alone, ssim after lutyuv on both sides, its own file.
	graph, parts = graphOf(t, runs[1])
	if strings.Count(graph, "lutyuv=y=gammaval(0.5)") != 2 || strings.Contains(graph, "xpsnr") || strings.Contains(graph, "split") {
		t.Errorf("lift graph: %s", graph)
	}
	if want := "[d0][r0]ssim=stats_file=/w/stats/lift.log[o0]"; !slices.Contains(parts, want) {
		t.Errorf("no %s in %v", want, parts)
	}
	for i, p := range parts[:2] {
		if !strings.Contains(p, "settb=1/1000,setpts=N*42") || !strings.HasSuffix(p, "lutyuv=y=gammaval(0.5)[r0]") && !strings.HasSuffix(p, "lutyuv=y=gammaval(0.5)[d0]") {
			t.Errorf("chain %d: %s", i, p)
		}
	}
	if got := outputsOf(t, runs[1]); !slices.Equal(got, []string{"[o0]"}) {
		t.Errorf("mapped outputs %v", got)
	}

	// Run 3: libvmaf alone, on the plain pictures (no lift), encode first.
	graph, parts = graphOf(t, runs[2])
	if strings.Contains(graph, "lutyuv") || strings.Contains(graph, "split") || strings.Contains(graph, "ssim") || strings.Contains(graph, "xpsnr") {
		t.Errorf("vmaf graph: %s", graph)
	}
	if want := "[d0][r0]libvmaf=log_path=/w/stats/vmaf.json:log_fmt=json[o0]"; !slices.Contains(parts, want) {
		t.Errorf("no %s in %v", want, parts)
	}
	if !strings.HasPrefix(parts[0], "[0:2]settb=1/1000,setpts=N*42,format=yuv420p[r0]") ||
		!strings.HasPrefix(parts[1], "[1:1]crop=1280:720:0:0,settb=1/1000,setpts=N*42,format=yuv420p[d0]") {
		t.Errorf("vmaf chains: %v", parts[:2])
	}
	if got := outputsOf(t, runs[2]); !slices.Equal(got, []string{"[o0]"}) {
		t.Errorf("mapped outputs %v", got)
	}

	// Every run has the same inputs and windows.
	head := func(run []string) string { return strings.Join(run[:slices.Index(run, "-filter_complex")], " ") }
	for i := 1; i < len(runs); i++ {
		if head(runs[0]) != head(runs[i]) {
			t.Errorf("inputs of run %d differ:\n%s\n%s", i, head(runs[0]), head(runs[i]))
		}
	}
}

func TestMeasureArgsVMAFWithoutLift(t *testing.T) {
	t.Parallel()
	// The VMAF run is the last run whether or not the lift is there; the
	// first run never carries libvmaf.
	m := measureSpec()
	m.VMAF = true
	runs := MeasureArgs(m)
	if len(runs) != 2 {
		t.Fatalf("got %d runs, want 2", len(runs))
	}
	if g, _ := graphOf(t, runs[0]); strings.Contains(g, "libvmaf") || strings.Contains(g, "lutyuv") {
		t.Errorf("first run: %s", g)
	}
	if g, _ := graphOf(t, runs[1]); !strings.Contains(g, "libvmaf=log_path=/w/stats/vmaf.json") || strings.Contains(g, "lutyuv") {
		t.Errorf("last run: %s", g)
	}
}

func TestMeasureArgsEscapesPaths(t *testing.T) {
	t.Parallel()
	m := measureSpec()
	m.VMAF = true
	m.StatsDir = `/w/a:b c,d'e[f];g\h`
	runs := MeasureArgs(m)
	_, parts := graphOf(t, runs[0])
	// Option level: \ ' : escaped; graph level: \ ' [ ] , ; escaped on top.
	esc := `/w/a\\:b c\,d\\\'e\[f\]\;g\\\\h`
	want := "[d0][r0]ssim=stats_file=" + esc + "/ssim.log[o0]"
	if !slices.Contains(parts, want) {
		t.Errorf("no %s in %v", want, parts)
	}
	if len(parts) != 4 {
		t.Errorf("an unescaped separator split the graph into %d parts: %v", len(parts), parts)
	}
	// The libvmaf run's path is escaped the same way, its own option after it.
	_, parts = graphOf(t, runs[1])
	if want := "[d0][r0]libvmaf=log_path=" + esc + "/vmaf.json:log_fmt=json[o0]"; !slices.Contains(parts, want) || len(parts) != 3 {
		t.Errorf("vmaf run: %v", parts)
	}
}

// shellQuote is s as one word of a POSIX shell: as it is when it has nothing
// special, in single quotes otherwise.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// fixedSpec is the measurement the printed command lines are for.
func fixedSpec() MeasureSpec {
	return MeasureSpec{
		Ref: "/tmp/ref.mkv", DurMs: 10_000, Dist: "/tmp/dist.mkv",
		OutW: 1920, OutH: 1080, Lift: true, XPSNR: true, StatsDir: "/tmp/qm",
	}
}

// printMeasureCmds writes the runs of MeasureArgs(m) as shell command lines,
// one per run, to w.
func printMeasureCmds(w io.Writer, m MeasureSpec) {
	for _, run := range MeasureArgs(m) {
		line := []string{"ffmpeg"}
		for _, a := range run {
			line = append(line, shellQuote(a))
		}
		fmt.Fprintln(w, strings.Join(line, " "))
	}
}

// ExampleMeasureArgs shows the command lines for a 10 s window of a 1080p
// pair with the lift: a run for ssim and xpsnr, a run for the lift. They are
// the lines to try by hand on another ffmpeg (the directory in StatsDir must
// exist).
func ExampleMeasureArgs() {
	printMeasureCmds(os.Stdout, fixedSpec())
	// Output:
	// ffmpeg -hide_banner -nostdin -an -sn -dn -ss 0.000 -t 10.000 -protocol_whitelist file -i file:/tmp/ref.mkv -an -sn -dn -ss 0.000 -t 10.000 -protocol_whitelist file -i file:/tmp/dist.mkv -filter_complex '[0:0]settb=1/1000,setpts=N*42,format=yuv420p,split=2[r0][r1];[1:0]crop=1920:1080:0:0,settb=1/1000,setpts=N*42,format=yuv420p,split=2[d0][d1];[d0][r0]ssim=stats_file=/tmp/qm/ssim.log[o0];[r1][d1]xpsnr=stats_file=/tmp/qm/xpsnr.log[o1]' -map '[o0]' -f null - -map '[o1]' -f null -
	// ffmpeg -hide_banner -nostdin -an -sn -dn -ss 0.000 -t 10.000 -protocol_whitelist file -i file:/tmp/ref.mkv -an -sn -dn -ss 0.000 -t 10.000 -protocol_whitelist file -i file:/tmp/dist.mkv -filter_complex '[0:0]settb=1/1000,setpts=N*42,format=yuv420p,lutyuv=y=gammaval(0.5)[r0];[1:0]crop=1920:1080:0:0,settb=1/1000,setpts=N*42,format=yuv420p,lutyuv=y=gammaval(0.5)[d0];[d0][r0]ssim=stats_file=/tmp/qm/lift.log[o0]' -map '[o0]' -f null -
}

// TestWriteMeasureCmds writes the lines of ExampleMeasureArgs, with a
// header, to the file named by QM_CMDS_OUT (skipped without it); that is how
// the file for trying them on another machine is made.
func TestWriteMeasureCmds(t *testing.T) {
	t.Parallel()
	out := os.Getenv("QM_CMDS_OUT")
	if out == "" {
		t.Skip("QM_CMDS_OUT not set")
	}
	var b strings.Builder
	b.WriteString("# MeasureArgs for Ref /tmp/ref.mkv 0:0, Dist /tmp/dist.mkv 0:0, 1920x1080, 10 s from 0, Lift, no VMAF.\n" +
		"# Run 1 writes ssim.log and xpsnr.log, run 2 lift.log, in /tmp/qm. Needs: mkdir -p /tmp/qm\n")
	printMeasureCmds(&b, fixedSpec())
	if err := os.WriteFile(out, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMeasureArgsBadInput(t *testing.T) {
	t.Parallel()
	// An input InputArgs refuses (a LAN URL) must not become a command that
	// reads it: it reads /dev/null and fails, like the other probe commands.
	m := measureSpec()
	m.Ref = "http://192.168.1.5/x.mkv"
	run := MeasureArgs(m)[0]
	if strings.Contains(strings.Join(run, " "), "192.168") {
		t.Errorf("unsafe input kept: %v", run)
	}
}

const (
	ssimFixture = "n:1 Y:0.991234 U:0.995000 V:0.996000 All:0.992345 (21.12)\n" +
		"n:2 Y:0.981234 U:0.985000 V:0.986000 All:0.982345 (17.52)\n" +
		"n:3 Y:0.971234 U:0.975000 V:0.976000 All:0.972345 (15.59)\n" +
		"n:4 Y:0.961234 U:0.965000 V:0.966000 All:0.962345 (14.24)\n"
	xpsnrFixture = "n:    1  XPSNR y: 40.0000  XPSNR u: 44.0000  XPSNR v: 45.0000\n" +
		"n:    2  XPSNR y: 38.0000  XPSNR u: 42.0000  XPSNR v: 43.0000\n" +
		"n:    3  XPSNR y:  inf  XPSNR u:  inf  XPSNR v:  inf\n" +
		// ffmpeg 8 and later end the file with its own pooled figures, not a frame.
		"\nXPSNR average, 3 frames  y: 1.0000  u: 2.0000  v: 3.0000  (minimum: 1.0000)\n"
	vmafFixture = `{"version": "3.0.0", "frames": [], "pooled_metrics": {"vmaf": {"min": 80.1, "max": 99.5, "mean": 93.25, "harmonic_mean": 92.9}}}`
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestParseScores(t *testing.T) {
	t.Parallel()
	lift := "n:1 Y:0.900000 U:0.995000 V:0.996000 All:0.950000 (13.01)\n" +
		"n:2 Y:0.800000 U:0.985000 V:0.986000 All:0.940000 (12.22)\n"
	q, err := ParseScores([]byte(ssimFixture), []byte(lift), []byte(xpsnrFixture), []byte(vmafFixture))
	if err != nil {
		t.Fatal(err)
	}
	if q.Frames != 4 {
		t.Errorf("Frames = %d", q.Frames)
	}
	// SSIM is the mean of All, not Y.
	if want := (0.992345 + 0.982345 + 0.972345 + 0.962345) / 4; !near(q.SSIM, want) {
		t.Errorf("SSIM = %v, want %v", q.SSIM, want)
	}
	// Four frames: the 5th-percentile frame is the worst one.
	if !near(q.SSIMP5, 0.962345) {
		t.Errorf("SSIMP5 = %v", q.SSIMP5)
	}
	// Lift is the mean of Y after the lift, not All.
	if !near(q.Lift, 0.85) {
		t.Errorf("Lift = %v", q.Lift)
	}
	// XPSNR: the "inf" frame is left out, the lowest plane (y) is reported.
	if !near(q.XPSNR, 39) {
		t.Errorf("XPSNR = %v", q.XPSNR)
	}
	if !near(q.VMAF, 93.25) {
		t.Errorf("VMAF = %v", q.VMAF)
	}
}

func TestParseScoresPercentile(t *testing.T) {
	t.Parallel()
	// 100 frames All = 0.001 * n (n 1..100) in a scrambled order: the 5th
	// percentile frame (nearest rank) is the 5th lowest, 0.005.
	var b strings.Builder
	for i := range 100 {
		n := (i*37)%100 + 1
		v := strconv.FormatFloat(float64(n)/1000, 'f', 6, 64)
		b.WriteString("n:" + strconv.Itoa(i+1) + " Y:" + v + " U:1 V:1 All:" + v + " (9.9)\n")
	}
	q, err := ParseScores([]byte(b.String()), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if q.Frames != 100 || !near(q.SSIMP5, 0.005) {
		t.Errorf("Frames %d SSIMP5 %v", q.Frames, q.SSIMP5)
	}
	// 21 frames: ceil(5 % of 21) = 2, the second lowest.
	b.Reset()
	for i := range 21 {
		v := strconv.FormatFloat(float64(21-i)/100, 'f', 2, 64)
		b.WriteString("n:" + strconv.Itoa(i+1) + " Y:" + v + " All:" + v + " (9.9)\n")
	}
	q, err = ParseScores([]byte(b.String()), nil, nil, nil)
	if err != nil || !near(q.SSIMP5, 0.02) {
		t.Errorf("SSIMP5 %v err %v", q.SSIMP5, err)
	}
}

func TestParseScoresOptionalLogs(t *testing.T) {
	t.Parallel()
	// Only the ssim log: the rest is not measured and 0, no error.
	q, err := ParseScores([]byte(ssimFixture), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if q.Lift != 0 || q.XPSNR != 0 || q.VMAF != 0 {
		t.Errorf("unmeasured figures not 0: %+v", q)
	}
	// Every XPSNR frame "inf" (the encode equals the source), a garbled
	// VMAF log: recorded as 0, nothing fails.
	q, err = ParseScores([]byte(ssimFixture), nil,
		[]byte("n:    1  XPSNR y:  inf  XPSNR u:  inf  XPSNR v:  inf\n"), []byte("{broken"))
	if err != nil || q.XPSNR != 0 || q.VMAF != 0 {
		t.Errorf("%+v %v", q, err)
	}
	// ssim lines with a CRLF and junk around them.
	q, err = ParseScores([]byte("junk\r\n"+ssimFixture+"\r\n\r\nn:5 Y:nan U:1 V:1 All:nan (nan)\n"), nil, nil, nil)
	if err != nil || q.Frames != 4 {
		t.Errorf("Frames %d err %v", q.Frames, err)
	}
}

func TestParseScoresErrors(t *testing.T) {
	t.Parallel()
	for name, ssim := range map[string]string{"empty": "", "blank": "\n\n", "junk": "Error linking filters\n", "no All": "n:1 Y:0.9\n"} {
		if _, err := ParseScores([]byte(ssim), nil, nil, nil); err == nil {
			t.Errorf("%s ssim log: no error", name)
		}
	}
	// A lift log with text and no frame: a lift of 0 would hide the failure.
	if _, err := ParseScores([]byte(ssimFixture), []byte("junk\n"), nil, nil); err == nil {
		t.Error("an unreadable lift log: no error")
	}
}

func TestHasFilter(t *testing.T) {
	t.Parallel()
	list := []byte("Filters:\n" +
		"  T.. = Timeline support\n" +
		"  .S. = Slice threading\n" +
		"  ------\n" +
		" ... psnr             VV->V      Calculate the PSNR between two video streams.\n" +
		" T.. xpsnr            VV->V      Calculate the extended perceptually weighted peak signal-to-noise ratio (XPSNR) between two video streams.\n" +
		" TS. ssim             VV->V      Calculate the SSIM between two video streams.\n" +
		" ... ssim360          VV->V      Calculate the SSIM between two 360 video streams.\n" +
		" TS lutyuv            V->V       Compute and apply a lookup table to the YUV input video.\n" + // ffmpeg 8+: two flags
		" .. libvmaf           VV->V      Calculate the VMAF between two video streams.\n")
	for name, want := range map[string]bool{"xpsnr": true, "ssim": true, "psnr": true, "libvmaf": true, "lutyuv": true, "libvmaf2": false, "ssim36": false,
		"ssim360": true, "Calculate": false, "=": false, "": false} {
		if got := HasFilter(list, name); got != want {
			t.Errorf("HasFilter(%q) = %v, want %v", name, got, want)
		}
	}
	if HasFilter(nil, "ssim") {
		t.Error("HasFilter on nothing")
	}
}

// TestMeasureRealRun runs the arguments on this machine's ffmpeg: two tiny
// test-source clips (the second a coarser encode, then a smaller one), every
// run of MeasureArgs and ParseScores on the files they wrote, with a stats
// directory whose name needs the filtergraph escapes.
func TestMeasureRealRun(t *testing.T) {
	t.Parallel()
	ff := needFFmpeg(t)
	out, err := exec.Command(ff, "-hide_banner", "-filters").Output()
	if err != nil {
		t.Skip("ffmpeg -filters failed")
	}
	for _, f := range []string{"ssim", "lutyuv", "split", "crop"} {
		if !HasFilter(out, f) {
			t.Skipf("ffmpeg has no %s filter", f)
		}
	}
	hasXPSNR, hasVMAF := HasFilter(out, "xpsnr"), HasFilter(out, "libvmaf")

	dir := t.TempDir()
	clip := func(name string, q string, size string) string {
		p := filepath.Join(dir, name)
		args := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=" + size + ":rate=24:duration=4",
			"-c:v", "mpeg4", "-q:v", q, "-pix_fmt", "yuv420p", p}
		if b, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
			t.Fatalf("clip %s: %v %s", name, err, b)
		}
		return p
	}
	ref := clip("ref.mkv", "2", "640x360")
	dist := clip("dist.mkv", "12", "640x360")
	small := filepath.Join(dir, "small.mkv")
	if b, err := exec.Command(ff, "-v", "error", "-y", "-i", ref, "-vf", "scale=320:180", "-c:v", "mpeg4", "-q:v", "8", small).CombinedOutput(); err != nil {
		t.Fatalf("small: %v %s", err, b)
	}

	run := func(t *testing.T, m MeasureSpec) QScore {
		t.Helper()
		m.StatsDir = filepath.Join(dir, "stats: a,b'c [d];e", t.Name())
		if err := os.MkdirAll(m.StatsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for i, args := range MeasureArgs(m) {
			if b, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
				t.Fatalf("run %d: %v\n%s\n%v", i, err, b, args)
			}
		}
		rd := func(name string) []byte {
			b, _ := os.ReadFile(filepath.Join(m.StatsDir, name))
			return b
		}
		q, err := ParseScores(rd(MeasureSSIMLog), rd(MeasureLiftLog), rd(MeasureXPSNRLog), rd(MeasureVMAFLog))
		if err != nil {
			t.Fatalf("ParseScores: %v", err)
		}
		return q
	}
	check := func(t *testing.T, q QScore, m MeasureSpec) {
		t.Helper()
		if q.Frames != 48 {
			t.Errorf("Frames = %d, want 48 (2 s at 24 fps)", q.Frames)
		}
		if q.SSIM < 0.8 || q.SSIM >= 1 || q.SSIMP5 > q.SSIM+1e-9 || q.SSIMP5 < 0.5 {
			t.Errorf("SSIM %v p5 %v", q.SSIM, q.SSIMP5)
		}
		if m.Lift && (q.Lift < 0.5 || q.Lift >= 1) {
			t.Errorf("Lift = %v", q.Lift)
		}
		if m.XPSNR && q.XPSNR < 25 {
			t.Errorf("XPSNR = %v", q.XPSNR)
		}
		if m.VMAF && q.VMAF < 10 {
			t.Errorf("VMAF = %v", q.VMAF)
		}
	}

	t.Run("same size", func(t *testing.T) {
		m := MeasureSpec{Ref: ref, RefStartMs: 500, DurMs: 2000, Dist: dist, DistStartMs: 500,
			OutW: 640, OutH: 360, Lift: true, XPSNR: hasXPSNR, VMAF: hasVMAF}
		q := run(t, m)
		check(t, q, m)
		// A coarser encode must score lower than a finer one on the same window.
		fine := m
		fine.Dist = ref
		if f := run(t, fine); f.SSIM <= q.SSIM {
			t.Errorf("source vs itself %v is not above the coarse encode %v", f.SSIM, q.SSIM)
		}
	})
	t.Run("downscale", func(t *testing.T) {
		m := MeasureSpec{Ref: ref, RefStartMs: 500, DurMs: 2000, Dist: small, DistStartMs: 500,
			OutW: 320, OutH: 180, Downscale: true, Lift: true, XPSNR: hasXPSNR}
		check(t, run(t, m), m)
	})
	t.Run("cropped", func(t *testing.T) {
		// An encode padded past the declared size (a coded size rounded up)
		// is cut back to it and matches the source of that size.
		padded := filepath.Join(dir, "padded.mkv")
		args := []string{"-v", "error", "-y", "-i", dist, "-vf", "pad=640:368:0:0", "-c:v", "mpeg4", "-q:v", "12", padded}
		if b, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
			t.Fatalf("padded: %v %s", err, b)
		}
		m := MeasureSpec{Ref: ref, RefStartMs: 500, DurMs: 2000, Dist: padded, DistStartMs: 500,
			OutW: 640, OutH: 360, XPSNR: hasXPSNR}
		q := run(t, m)
		check(t, q, m)
		if q.SSIM < 0.9 {
			t.Errorf("SSIM of a padded copy = %v: not cropped to the picture", q.SSIM)
		}
	})
}

// A probe window as the optimizer runs it, end to end on the CPU: a source
// with two B-frames of delay (as the BDRip of job 82), its window cut at a
// mid-frame point by OptimizeWindowArgs, encoded at CRF 16 and measured by
// MeasureArgs from the same point. The encode holds the window's frames and
// pairs with the source frame for frame: SSIM above .97. A window shifted
// by a few frames (the QSV decoder's fault on the server) scores far under.
func TestOptimizeWindowMeasuredAligned(t *testing.T) {
	t.Parallel()
	ff := needFFmpeg(t)
	fp, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("no ffprobe")
	}
	for _, enc := range []string{"libx264", "libx265"} {
		if exec.Command(ff, "-hide_banner", "-h", "encoder="+enc).Run() != nil {
			t.Skipf("no %s", enc)
		}
	}
	out, err := exec.Command(ff, "-hide_banner", "-filters").Output()
	if err != nil || !HasFilter(out, "ssim") {
		t.Skip("no ssim filter")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if b, err := exec.Command(ff, "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=12",
		"-c:v", "libx264", "-bf", "2", "-g", "50", "-crf", "10", "-pix_fmt", "yuv420p", src).CombinedOutput(); err != nil {
		t.Fatalf("source: %v %s", err, b)
	}
	if b, _ := exec.Command(fp, "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=has_b_frames", "-of", "csv=p=0", src).Output(); strings.TrimSpace(string(b)) != "2" {
		t.Fatalf("the source has has_b_frames %q, want 2", b)
	}

	const startMs, durMs = 4_020, 4_000 // halfway between two frames, as seekMs puts it
	frames := func(p string) int {
		b, err := exec.Command(fp, "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=size", "-of", "csv=p=0", p).Output()
		if err != nil {
			t.Fatal(err)
		}
		return len(strings.Fields(string(b)))
	}
	score := func(t *testing.T, dist string) QScore {
		t.Helper()
		m := MeasureSpec{Ref: src, RefStartMs: startMs, DurMs: durMs, Dist: dist, OutW: 320, OutH: 180, XPSNR: HasFilter(out, "xpsnr"), StatsDir: filepath.Join(dir, "stats-"+filepath.Base(dist))}
		if err := os.MkdirAll(m.StatsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for i, args := range MeasureArgs(m) {
			if b, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
				t.Fatalf("measure run %d: %v\n%s", i, err, b)
			}
		}
		rd := func(n string) []byte { b, _ := os.ReadFile(filepath.Join(m.StatsDir, n)); return b }
		q, err := ParseScores(rd(MeasureSSIMLog), nil, rd(MeasureXPSNRLog), nil)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}

	win := filepath.Join(dir, "win.mkv")
	v := OptimizeVideo{Index: 0, Rate: RateControl{Mode: RateCRF, Value: 16}, Src: VideoStream{Codec: "h264", Width: 320, Height: 180, PixFmt: "yuv420p", BitDepth: 8}}
	args, err := OptimizeWindowArgs(src, win, startMs, durMs, v, OptimizeEncoder{Quality: RateCRF})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
		t.Fatalf("window encode: %v %s", err, b)
	}
	q := score(t, win)
	if n := frames(win); n != 100 || q.Frames != 100 {
		t.Errorf("the encode holds %d frames, %d compared; want 100 (4 s at 25 fps)", n, q.Frames)
	}
	if q.SSIM < .97 || q.SSIMP5 < .95 {
		t.Errorf("SSIM %.4f p5 %.4f at CRF 16: the window does not pair with the source", q.SSIM, q.SSIMP5)
	}

	// the same encode five frames late, as the QSV decoder gave it: the
	// measurement must see it (what minSaneSSIM and the frame check catch)
	late := filepath.Join(dir, "late.mkv")
	if b, err := exec.Command(ff, "-v", "error", "-y", "-ss", "3.820", "-t", "4", "-i", src, "-c:v", "libx265", "-crf", "16",
		"-x265-params", "log-level=error", "-pix_fmt", "yuv420p", late).CombinedOutput(); err != nil {
		t.Fatalf("late: %v %s", err, b)
	}
	if l := score(t, late); l.SSIM >= .90 {
		t.Errorf("a window five frames late measured SSIM %.4f, not caught", l.SSIM)
	}
}
