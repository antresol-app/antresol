package media

import (
	"slices"
	"strings"
	"testing"
)

func TestParseVideoPackets(t *testing.T) {
	t.Parallel()
	// The lines are the shape ffprobe prints: pts_time,dts_time,size, with its
	// trailing comma. A parser that wants exactly two fields would pass the
	// old fixtures and fail on real output.
	csv := "0.000000,0.000000,100,\n" +
		"9.900000,9.860000,200,\n" +
		"10.000000,9.960000,400,\n" +
		"N/A,N/A,999,\n" + // no time at all: skipped
		"N/A,10.500000,50,\n" + // no pts: the dts stands in, window 1
		"\n" +
		"junk\n" +
		"12.5,12.4,notanumber,\n" +
		"-0.040000,-0.080000,5,\n" + // a reordered frame before the start: first window
		"21.000000,20.960000,777,\n" // in the trailing partial window of a 20.5 s file: dropped
	w := ParseVideoPackets([]byte(csv), 20_500)
	if len(w) != 2 {
		t.Fatalf("got %d windows, want 2: %+v", len(w), w)
	}
	want := []QWindow{{StartMs: 0, DurMs: 10_000, Bytes: 305, Frames: 3}, {StartMs: 10_000, DurMs: 10_000, Bytes: 450, Frames: 2}}
	for i := range want {
		if w[i] != want[i] {
			t.Errorf("window %d = %+v, want %+v", i, w[i], want[i])
		}
	}
}

func TestParseVideoPacketsStartTime(t *testing.T) {
	t.Parallel()
	// A 40 s broadcast capture whose clock starts at 601.4 s: ffprobe prints
	// the packet times on that clock and, last, the start time of the file on
	// a line of its own. ffmpeg's -ss counts from that start.
	csv := "601.400000,601.320000,4508,\n" +
		"611.300000,611.260000,100,\n" + // 9.92 s in: window 0
		"611.400000,611.360000,200,\n" + // 10.02 s in: window 1
		"631.000000,630.960000,300,\n" + // 29.62 s: window 2
		"641.300000,641.260000,50,\n" + // 39.92 s: window 3
		"601.376778\n"
	w := ParseVideoPackets([]byte(csv), 40_000)
	if len(w) != 4 {
		t.Fatalf("got %d windows, want 4: %+v", len(w), w)
	}
	for i, want := range []int64{4608, 200, 300, 50} {
		if w[i].Bytes != want || w[i].StartMs != int64(i)*10_000 {
			t.Errorf("window %d = %+v, want %d bytes", i, w[i], want)
		}
	}

	// The same file with a start time ffprobe could not give ("N/A", a raw
	// stream) is read from 0: the packets fall past the end and are dropped.
	w = ParseVideoPackets([]byte(strings.Replace(csv, "601.376778", "N/A", 1)), 40_000)
	for _, x := range w {
		if x.Bytes != 0 {
			t.Errorf("no start time: %+v", x)
		}
	}

	// A short capture: one window, its packets counted.
	short := "601.400000,601.320000,10,\n604.000000,603.960000,20,\n601.376778\n"
	if w = ParseVideoPackets([]byte(short), 5_000); len(w) != 1 || w[0].Bytes != 30 {
		t.Errorf("short capture: %+v", w)
	}
}

func TestParseVideoPacketsEmptyWindowsAndShortFile(t *testing.T) {
	t.Parallel()
	w := ParseVideoPackets([]byte("0.0,0.0,10,\n25.0,24.9,30,\n"), 30_000)
	if len(w) != 3 || w[0].Bytes != 10 || w[1].Bytes != 0 || w[2].Bytes != 30 {
		t.Fatalf("a window without packets stays in the list: %+v", w)
	}
	short := ParseVideoPackets([]byte("0.0,0.0,10,\n4.0,3.9,20,\n"), 5_000)
	if len(short) != 1 || short[0].DurMs != 5_000 || short[0].Bytes != 30 {
		t.Fatalf("a file under 10 s is one window of its length: %+v", short)
	}
	if ParseVideoPackets([]byte("0.0,0.0,10,\n"), 0) != nil {
		t.Fatal("no duration, no windows")
	}
}

func TestParseKeyframeLuma(t *testing.T) {
	t.Parallel()
	stderr := "ffmpeg version x\n" +
		"[Parsed_metadata_2 @ 0x6000] lavfi.signalstats.YAVG=99.0\n" + // no frame line before it
		"[Parsed_metadata_2 @ 0x6000] frame:0    pts:0       pts_time:0\n" +
		"[Parsed_metadata_2 @ 0x6000] lavfi.signalstats.YAVG=20.0\n" +
		"[Parsed_metadata_2 @ 0x6000] frame:1    pts:120120  pts_time:5.005\n" +
		"[Parsed_metadata_2 @ 0x6000] lavfi.signalstats.YAVG=40.5\n" +
		"[Parsed_metadata_2 @ 0x6000] frame:2    pts:480480  pts_time:20.02\n" +
		"[Parsed_metadata_2 @ 0x6000] lavfi.signalstats.YAVG=130\n" +
		// the progress line ends in a carriage return: a frame line may follow it
		"frame=    3 fps=0.0 q=-0.0 size=N/A time=00:00:20.02 bitrate=N/A speed=60x    \r" +
		"[Parsed_metadata_2 @ 0x6000] frame:3    pts:481000  pts_time:20.5\n" +
		"[Parsed_metadata_2 @ 0x6000] lavfi.signalstats.YAVG=nan\n" + // not a number: skipped
		"[Parsed_metadata_2 @ 0x6000] frame:4    pts:482000  pts_time:N/A\n" +
		"[Parsed_metadata_2 @ 0x6000] lavfi.signalstats.YAVG=7\n" + // no time: skipped
		"[Parsed_metadata_2 @ 0x6000] frame:5    pts:483000  pts_time:29.999\n" +
		"[Parsed_metadata_2 @ 0x6000] lavfi.signalstats.YAVG=150\n" +
		"video:0kB audio:0kB\n"
	got := ParseKeyframeLuma([]byte(stderr))
	want := map[int64]LumaStat{
		0: {Mean: 30.25, Min: 20},
		2: {Mean: 140, Min: 130},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("window %d = %+v, want %+v", k, got[k], v)
		}
	}
}

// qTestWindows is a file of n windows with Bytes 1000+index, the way the
// picker tests build their sources; spike sets the bytes of one window.
func qTestWindows(n int, spike map[int]int64) []QWindow {
	all := make([]QWindow, n)
	for i := range all {
		all[i] = QWindow{StartMs: int64(i) * 10_000, DurMs: 10_000, Bytes: int64(1000 + i)}
		if b, ok := spike[i]; ok {
			all[i].Bytes = b
		}
	}
	return all
}

func TestPickWindows(t *testing.T) {
	t.Parallel()
	// 600 s, 60 windows, the first and last 18 s (windows 0, 1 and 58, 59
	// are in them) are the edges.
	all := qTestWindows(60, map[int]int64{
		0: 99_999, 58: 99_999, // the heaviest, but in the edges
		2: 9000, 3: 8500, // 3 is next to 2: too near
		20: 8000, 50: 7000,
		40: 6000, // a fourth heavy one: over the limit
	})
	luma := map[int64]LumaStat{
		58: {Mean: 5, Min: 30},  // the darkest, but in the edge
		10: {Mean: 10, Min: 5},  // a fade to black: a keyframe at 5
		15: {Mean: 60, Min: 30}, // too bright
		30: {Mean: 30, Min: 25}, // dark, but next to 31
		31: {Mean: 28, Min: 22}, // dark
		12: {Mean: 35, Min: 20}, // dark
		40: {Mean: 45, Min: 20}, // dark, but a third
	}
	got := PickWindows(all, luma, 600_000)

	type pick struct {
		start int64
		kind  string
	}
	want := []pick{
		{20_000, QKindHeavy}, {120_000, QKindDark}, {200_000, QKindHeavy},
		{310_000, QKindDark}, {320_000, QKindNormal}, {500_000, QKindHeavy},
	}
	var have []pick
	for _, w := range got {
		have = append(have, pick{w.StartMs, w.Kind})
	}
	if !slices.Equal(have, want) {
		t.Fatalf("picked %v, want %v", have, want)
	}
	for _, w := range got {
		if w.DurMs != 10_000 || w.Bytes != all[w.StartMs/10_000].Bytes {
			t.Errorf("window %+v does not carry its source", w)
		}
		if l := luma[w.StartMs/10_000].Mean; w.Luma != l {
			t.Errorf("window %d: Luma %v, want %v", w.StartMs, w.Luma, l)
		}
	}
	// 32 is the median of the 51 windows left (bytes 1000+index, with the
	// two spikes at the top): the 26th by bytes.
	if got[4].StartMs != 320_000 {
		t.Errorf("median window %+v", got[4])
	}
}

func TestPickWindowsSpacing(t *testing.T) {
	t.Parallel()
	// Heavy windows come in clusters: every pick keeps 60 s from the others.
	spike := map[int]int64{}
	for i := 10; i < 50; i++ {
		spike[i] = 5000 + int64(i) // heavier to the right
	}
	got := PickWindows(qTestWindows(60, spike), nil, 600_000)
	var heavy []int64
	for _, w := range got {
		if w.Kind == QKindHeavy {
			heavy = append(heavy, w.StartMs)
		}
	}
	if !slices.Equal(heavy, []int64{370_000, 430_000, 490_000}) {
		t.Fatalf("heavy windows %v", heavy)
	}
	for i, a := range heavy {
		for _, b := range heavy[i+1:] {
			if b-a < 60_000 {
				t.Errorf("windows %d and %d are under 60 s apart", a, b)
			}
		}
	}
}

func TestPickWindowsDarkThresholds(t *testing.T) {
	t.Parallel()
	// Flat bytes: the heavy windows are the first three that keep their
	// distance (2, 8, 14), so the dark candidates sit well away from them.
	all := qTestWindows(60, nil)
	for i := range all {
		all[i].Bytes = 1000
	}
	luma := map[int64]LumaStat{
		25: {Mean: 50, Min: 30},     // the mean must be under 50
		35: {Mean: 40, Min: 18},     // the darkest keyframe must be over 18
		45: {Mean: 49.9, Min: 18.1}, // dark
	}
	var dark []int64
	for _, w := range PickWindows(all, luma, 600_000) {
		if w.Kind == QKindDark {
			dark = append(dark, w.StartMs)
		}
	}
	if !slices.Equal(dark, []int64{450_000}) {
		t.Fatalf("dark windows %v, want only 450000", dark)
	}
}

func TestPickWindowsDarkNotInCredits(t *testing.T) {
	t.Parallel()
	// 2000 s: the last 8 % is 1840-2000 s, the end credits. Window 184 is
	// the darkest but starts there; 183 ends exactly at 1840 s and is dark.
	// The heaviest window, 192, lies in the credits too: heavy keeps the
	// 3 % rule alone (its edge starts at 1940 s).
	all := qTestWindows(200, map[int]int64{192: 99_999, 10: 50_000, 50: 50_000})
	luma := map[int64]LumaStat{
		184: {Mean: 5, Min: 30},
		186: {Mean: 6, Min: 30},
		183: {Mean: 20, Min: 30},
		40:  {Mean: 30, Min: 25},
	}
	var dark, heavy []int64
	for _, w := range PickWindows(all, luma, 2_000_000) {
		switch w.Kind {
		case QKindDark:
			dark = append(dark, w.StartMs)
		case QKindHeavy:
			heavy = append(heavy, w.StartMs)
		}
	}
	if !slices.Equal(dark, []int64{400_000, 1_830_000}) {
		t.Errorf("dark windows %v, want 400000 and 1830000", dark)
	}
	if !slices.Equal(heavy, []int64{100_000, 500_000, 1_920_000}) {
		t.Errorf("heavy windows %v, want 100000, 500000 and 1920000", heavy)
	}
}

func TestPickWindowsMedian(t *testing.T) {
	t.Parallel()
	// 120 s: windows 1-10 are inside the edges. Bytes grow with the index, so
	// the heavy ones are 10 and, 60 s away, 4. Eight windows are left (1, 2, 3,
	// 5-9): the median of an even count is the upper one, window 6.
	all := qTestWindows(12, nil)
	for i := range all {
		all[i].Bytes = int64(100 * (i + 1))
	}
	var normal []int64
	for _, w := range PickWindows(all, nil, 120_000) {
		if w.Kind == QKindNormal {
			normal = append(normal, w.StartMs)
		}
	}
	if !slices.Equal(normal, []int64{60_000}) {
		t.Fatalf("median windows %v, want only 60000", normal)
	}
}

func TestPickWindowsEdgeBoundaries(t *testing.T) {
	t.Parallel()
	// 1000 s: the edge is 30 s. Window 3 starts exactly at it and window 96
	// ends exactly 30 s before the end: both are inside. Windows 2 and 97
	// are the heaviest but reach into the edges.
	all := qTestWindows(100, map[int]int64{2: 99_999, 97: 99_999, 3: 9000, 96: 8000})
	var heavy []int64
	for _, w := range PickWindows(all, nil, 1_000_000) {
		if w.StartMs == 20_000 || w.StartMs == 970_000 {
			t.Errorf("window in an edge picked: %+v", w)
		}
		if w.Kind == QKindHeavy {
			heavy = append(heavy, w.StartMs)
		}
	}
	if !slices.Contains(heavy, 30_000) || !slices.Contains(heavy, 960_000) {
		t.Fatalf("heavy windows %v, want 30000 and 960000 among them", heavy)
	}
}

func TestPickWindowsShortAndBlack(t *testing.T) {
	t.Parallel()
	// 25 s: two whole windows, the first one in the edge (3 % is 0.75 s).
	got := PickWindows(qTestWindows(2, nil), nil, 25_000)
	if len(got) < 1 || len(got) > 2 {
		t.Fatalf("25 s file: %+v", got)
	}
	if got[0].Kind != QKindHeavy || got[0].StartMs != 10_000 {
		t.Errorf("25 s file: %+v", got)
	}

	// Under one window: the edges leave nothing, the whole file is the window.
	got = PickWindows(ParseVideoPackets([]byte("0.0,0.0,10,\n4.0,3.9,20,\n"), 5_000), nil, 5_000)
	if len(got) != 1 || got[0].DurMs != 5_000 || got[0].Bytes != 30 {
		t.Errorf("5 s file: %+v", got)
	}

	// All black: no dark window, but the file is still probed.
	black := map[int64]LumaStat{}
	for i := int64(0); i < 60; i++ {
		black[i] = LumaStat{Mean: 16, Min: 16}
	}
	got = PickWindows(qTestWindows(60, nil), black, 600_000)
	if len(got) < 1 {
		t.Fatal("all-black file: no window")
	}
	for _, w := range got {
		if w.Kind == QKindDark {
			t.Errorf("all-black file: dark window %+v", w)
		}
	}

	// No packets anywhere, and nothing at all.
	empty := qTestWindows(3, map[int]int64{0: 0, 1: 0, 2: 0})
	if got = PickWindows(empty, nil, 30_000); len(got) != 1 {
		t.Errorf("no packets: %+v", got)
	}
	if PickWindows(nil, nil, 30_000) != nil {
		t.Error("no windows: want nil")
	}
}

func TestVideoPacketsArgs(t *testing.T) {
	t.Parallel()
	got := PacketArgs("/m/film.mkv", 2)
	want := []string{"-v", "error", "-protocol_whitelist", "file", "-select_streams", "2",
		"-show_entries", "packet=pts_time,dts_time,size:format=start_time", "-of", "csv=p=0", "file:/m/film.mkv"}
	if !slices.Equal(got, want) {
		t.Errorf("PacketArgs = %q", got)
	}
	// An input InputArgs refuses never reaches a command: it reads /dev/null.
	if g := PacketArgs("http://192.168.1.5/x.mkv", 0); g[len(g)-1] != "file:/dev/null" {
		t.Errorf("unsafe input: %q", g)
	}
	if g := PacketArgs("http://127.0.0.1:8080/x.mkv", 0); !slices.Contains(g, "http,tcp") || g[len(g)-1] != "http://127.0.0.1:8080/x.mkv" {
		t.Errorf("loopback input: %q", g)
	}
}

func TestLumaArgs(t *testing.T) {
	t.Parallel()
	got := strings.Join(LumaArgs("/m/film.mkv", 1), " ")
	want := "-hide_banner -nostdin -skip_frame nokey -protocol_whitelist file -i file:/m/film.mkv -map 0:1 " +
		"-vf scale=160:-2,format=yuv420p,signalstats,metadata=print:key=lavfi.signalstats.YAVG -f null -"
	if got != want {
		t.Errorf("LumaArgs =\n%s\nwant\n%s", got, want)
	}
	if g := LumaArgs("concat:a|b", 0); g[slices.Index(g, "-i")+1] != "file:concat:a|b" {
		t.Errorf("a name that looks like a protocol: %q", g)
	}
}

// MarkDark marks the windows PickWindows would judge dark, and no other.
func TestMarkDark(t *testing.T) {
	t.Parallel()
	all := []QWindow{{StartMs: 0}, {StartMs: 10_000}, {StartMs: 20_000}, {StartMs: 30_000, Kind: QKindHeavy}, {StartMs: 40_000}}
	luma := map[int64]LumaStat{
		0: {Mean: 30, Min: 25}, // dark
		1: {Mean: 30, Min: 10}, // a black frame in it: not dark
		2: {Mean: 80, Min: 60}, // bright
		3: {Mean: 20, Min: 19}, // dark, whatever it was
	}
	MarkDark(all, luma)
	want := []string{QKindDark, "", "", QKindDark, ""}
	for i, w := range all {
		if w.Kind != want[i] {
			t.Errorf("window %d: kind %q, want %q", i, w.Kind, want[i])
		}
	}
}
