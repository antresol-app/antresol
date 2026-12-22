package media

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHEVCTraceArgs(t *testing.T) {
	t.Parallel()
	a, err := HEVCTraceArgs("/m/.Film.mkv.optimize-7.part", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := "-hide_banner -nostdin -v info -protocol_whitelist file -i file:/m/.Film.mkv.optimize-7.part -map 0:2 -frames:v 1 -c copy -bsf:v trace_headers -f null -"
	if got := strings.Join(a, " "); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestHEVCRepairArgsGolden(t *testing.T) {
	t.Parallel()
	enc, mux, err := HEVCRepairArgs("/m/.F.mkv.optimize-7.part", "/m/.F.mkv.optimize-7.hevc.part",
		HEVCRepair{Index: 1, Width: 1920, Height: 1080, Disposition: "default", Streams: 3})
	if err != nil {
		t.Fatal(err)
	}
	wantEnc := "-hide_banner -loglevel error -nostdin -copyts -protocol_whitelist file -i file:/m/.F.mkv.optimize-7.part" +
		" -map 0:1 -c copy -bsf:v hevc_metadata=width=1920:height=1080 -output_ts_offset 10 -f mpegts -mpegts_copyts 1 pipe:1"
	if got := strings.Join(enc, " "); got != wantEnc {
		t.Errorf("enc\ngot  %s\nwant %s", got, wantEnc)
	}
	wantMux := "-hide_banner -loglevel error -nostdin -y -copyts -itsoffset -10 -f mpegts -i pipe:0" +
		" -protocol_whitelist file -i file:/m/.F.mkv.optimize-7.part" +
		" -map 1:0 -map 0:v:0 -map 1:2" +
		" -map_metadata 1 -map_metadata:s:0 1:s:0 -map_metadata:s:1 1:s:1 -map_metadata:s:2 1:s:2" +
		" -map_chapters 1 -c copy -bsf:1 filter_units=remove_types=35 -disposition:1 default -field_order:1 progressive" +
		" -avoid_negative_ts disabled -max_muxing_queue_size 4096 -f matroska /m/.F.mkv.optimize-7.hevc.part"
	if got := strings.Join(mux, " "); got != wantMux {
		t.Errorf("mux\ngot  %s\nwant %s", got, wantMux)
	}

	// a stream with delimiters of its own keeps them; no disposition is "0"
	_, mux, err = HEVCRepairArgs("/m/a.part", "/m/b.part", HEVCRepair{Index: 0, Width: 1280, Height: 720, Streams: 1, AUD: true})
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(mux, " "); strings.Contains(s, "filter_units") || !strings.Contains(s, "-disposition:0 0 ") ||
		!strings.Contains(s, "-map 0:v:0 -map_metadata 1 -map_metadata:s:0 1:s:0 ") {
		t.Errorf("mux %s", s)
	}

	// the declared colour, sample aspect ratio and field order are carried
	enc, mux, err = HEVCRepairArgs("/m/a.part", "/m/b.part", HEVCRepair{Index: 0, Width: 3840, Height: 2160, Streams: 1,
		Primaries: "bt2020", Transfer: "smpte2084", Space: "bt2020nc", Range: "tv", SAR: "1:1", FieldOrder: "tt"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := argValue(enc, "-bsf:v"), "hevc_metadata=width=3840:height=2160:colour_primaries=9:transfer_characteristics=16:matrix_coefficients=9:video_full_range_flag=0:sample_aspect_ratio=1/1"; got != want {
		t.Errorf("bsf %s, want %s", got, want)
	}
	if argValue(mux, "-field_order:0") != "tt" {
		t.Errorf("mux %v", mux)
	}
	// undeclared fields are left to the stream; full range, anamorphic
	enc, _, _ = HEVCRepairArgs("/m/a.part", "/m/b.part", HEVCRepair{Index: 0, Width: 720, Height: 576, Streams: 1,
		Primaries: "unknown", Range: "pc", SAR: "64:45"})
	if got, want := argValue(enc, "-bsf:v"), "hevc_metadata=width=720:height=576:video_full_range_flag=1:sample_aspect_ratio=64/45"; got != want {
		t.Errorf("bsf %s, want %s", got, want)
	}

	for _, r := range []HEVCRepair{{Index: 0, Width: 1, Height: 1, Streams: 1, Primaries: "nonsense"},
		{Index: 0, Width: 1, Height: 1, Streams: 1, Range: "full"}, {Index: 0, Width: 1, Height: 1, Streams: 1, SAR: "1/x"},
		{Index: 0, Width: 0, Height: 720, Streams: 1}, {Index: 2, Width: 1, Height: 1, Streams: 2}, {Index: -1, Width: 1, Height: 1, Streams: 1}} {
		if _, _, err := HEVCRepairArgs("/a", "/b", r); err == nil {
			t.Errorf("%+v: no error", r)
		}
	}
}

func TestDispositionArg(t *testing.T) {
	t.Parallel()
	if got := DispositionArg(map[string]int{"default": 1, "forced": 1, "dub": 0}); got != "default+forced" {
		t.Fatal(got)
	}
	if got := DispositionArg(map[string]int{"default": 0}); got != "0" {
		t.Fatal(got)
	}
}

// trace builds trace_headers' output: units are "Kind" followed by field
// lines.
func trace(blocks ...string) []byte {
	var b strings.Builder
	b.WriteString("Input #0, matroska,webm, from 'x':\n")
	for _, blk := range blocks {
		for _, l := range strings.Split(strings.TrimSpace(blk), "\n") {
			fmt.Fprintf(&b, "[trace_headers @ 0x6000012340] %s\n", strings.TrimSpace(l))
		}
	}
	b.WriteString("[out#0/null @ 0x600] video:6kB audio:0kB\n")
	return []byte(b.String())
}

const (
	vps     = "Video Parameter Set\n0           forbidden_zero_bit      0 = 0\n1           nal_unit_type      100000 = 32"
	sps1080 = "Sequence Parameter Set\n141         pic_height_in_luma_samples    000010000111001 = 1080"
	sps1088 = "Sequence Parameter Set\n141         pic_height_in_luma_samples    000010001000001 = 1088"
	pps     = "Picture Parameter Set\n0           forbidden_zero_bit      0 = 0"
	sei     = "Prefix Supplemental Enhancement Information\n0           forbidden_zero_bit      0 = 0\nUser Data Unregistered\n16          uuid_iso_iec_11578[0]   1 = 1"
	aud     = "Access Unit Delimiter\n0           forbidden_zero_bit      0 = 0"
	slice   = "Slice Segment Header\n0           first_slice_segment_in_pic_flag   1 = 1"
)

func TestParseHEVCTrace(t *testing.T) {
	t.Parallel()
	pkt := "Packet: 5980 bytes, key frame, pts 0, dts -83, duration 41."
	for name, c := range map[string]struct {
		out  []byte
		want HEVCHeaders
	}{
		// libx265: the sets are only stored
		"stored only": {trace("Extradata", vps, sps1080, pps, sei, pkt, slice), HEVCHeaders{Match: true}},
		// the stored SEI is not compared; a repeated set counts once
		"in-band, same": {trace("Extradata", vps, sps1080, pps, sei, pkt, vps, sps1080, pps, sei, slice), HEVCHeaders{InBand: true, Match: true}},
		"hvcC order, repeats": {trace("Extradata", vps, vps, sps1080, sps1080, pps, pps, pkt, aud, vps, sps1080, pps, sei, vps, sps1080, pps, slice),
			HEVCHeaders{InBand: true, Match: true, AUD: true}},
		// Mesa's own SPS
		"in-band, other": {trace("Extradata", vps, sps1080, pps, pkt, vps, sps1088, pps, slice), HEVCHeaders{InBand: true}},
		"nothing stored": {trace(pkt, vps, sps1088, pps, slice), HEVCHeaders{InBand: true}},
		// only the first packet's units count, and not the slice's fields
		"second packet": {trace("Extradata", vps, sps1080, pps, pkt, vps, sps1080, pps, slice, sps1088, pkt, sps1088, slice),
			HEVCHeaders{InBand: true, Match: true}},
	} {
		if got := ParseHEVCTrace(c.out); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func TestHEVCParamSetsMatchNoTrace(t *testing.T) {
	t.Parallel()
	run := func(ctx context.Context, args []string) ([]byte, error) { return []byte("something else\n"), nil }
	if _, err := HEVCParamSetsMatch(context.Background(), run, "/m/a.mkv", 0); err == nil {
		t.Fatal("no trace taken for an answer")
	}
	boom := errors.New("boom")
	run = func(ctx context.Context, args []string) ([]byte, error) { return nil, boom }
	if _, err := HEVCParamSetsMatch(context.Background(), run, "/m/a.mkv", 0); !errors.Is(err, boom) {
		t.Fatal(err)
	}
}

func shCmd(t *testing.T, ctx context.Context, script string) *exec.Cmd {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	return exec.CommandContext(ctx, "sh", "-c", script)
}

func TestRunPipeYielding(t *testing.T) {
	never := func() bool { return false }
	ctx := context.Background()
	t.Run("pipes", func(t *testing.T) {
		from := shCmd(t, ctx, "echo hello; echo world")
		to := shCmd(t, ctx, "tr a-z A-Z")
		var out bytes.Buffer
		to.Stdout = &out
		if err := RunPipeYielding(from, to, never, 10*time.Millisecond, 0); err != nil {
			t.Fatal(err)
		}
		if out.String() != "HELLO\nWORLD\n" {
			t.Fatalf("%q", out.String())
		}
	})
	t.Run("writer fails", func(t *testing.T) {
		// the reader ends fine on the end of its input: the run did not
		from := shCmd(t, ctx, "echo half; exit 3")
		to := shCmd(t, ctx, "cat >/dev/null")
		err := RunPipeYielding(from, to, never, 10*time.Millisecond, 0)
		if err == nil || !strings.Contains(err.Error(), "writer") {
			t.Fatal(err)
		}
	})
	t.Run("reader fails, the writer is killed", func(t *testing.T) {
		from := shCmd(t, ctx, "while :; do sleep 0.01; done")
		to := shCmd(t, ctx, "exit 4")
		start := time.Now()
		err := RunPipeYielding(from, to, never, 10*time.Millisecond, 0)
		if err == nil || !strings.Contains(err.Error(), "reader") || time.Since(start) > 5*time.Second {
			t.Fatal(err, time.Since(start))
		}
	})
	t.Run("cancel while held kills both", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		from := shCmd(t, cctx, "while :; do sleep 0.01; done")
		to := shCmd(t, cctx, "cat >/dev/null")
		done := make(chan error, 1)
		go func() { done <- RunPipeYielding(from, to, func() bool { return true }, 10*time.Millisecond, 0) }()
		time.Sleep(100 * time.Millisecond)
		cancel()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("a cancelled run succeeded")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a cancelled run went on")
		}
	})
	t.Run("time limit", func(t *testing.T) {
		from := shCmd(t, ctx, "while :; do sleep 0.01; done")
		to := shCmd(t, ctx, "cat >/dev/null")
		err := RunPipeYielding(from, to, never, 10*time.Millisecond, 100*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "time limit") {
			t.Fatal(err)
		}
	})
}

// matroskaCodecPrivate finds the first CodecPrivate element whose data is
// an hvcC (configurationVersion 1) and returns where its data starts and
// how long it is.
func matroskaCodecPrivate(b []byte) (start, n int, ok bool) {
	for i := bytes.Index(b, []byte{0x63, 0xA2}); i >= 0 && i+3 < len(b); {
		s := b[i+2]
		l, mask := 1, byte(0x80)
		for l <= 8 && s&mask == 0 {
			l++
			mask >>= 1
		}
		if l <= 8 && i+2+l < len(b) {
			v := int(s & (mask - 1))
			for k := 1; k < l; k++ {
				v = v<<8 | int(b[i+2+k])
			}
			if st := i + 2 + l; st+v <= len(b) && b[st] == 1 {
				return st, v, true
			}
		}
		j := bytes.Index(b[i+1:], []byte{0x63, 0xA2})
		if j < 0 {
			break
		}
		i += 1 + j
	}
	return 0, 0, false
}

// ffmpegRun runs ffmpeg, the FFmpegRun of the tests.
func ffmpegRun(ff string) FFmpegRun {
	return func(ctx context.Context, args []string) ([]byte, error) {
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, ff, args...)
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err != nil {
			err = fmt.Errorf("%v: %s", err, stderr.String())
		}
		return stderr.Bytes(), err
	}
}

func repairFile(t *testing.T, ff, in, out string, r HEVCRepair) {
	t.Helper()
	enc, mux, err := HEVCRepairArgs(in, out, r)
	if err != nil {
		t.Fatal(err)
	}
	var e1, e2 bytes.Buffer
	c1, c2 := exec.Command(ff, enc...), exec.Command(ff, mux...)
	c1.Stderr, c2.Stderr = &e1, &e2
	if err := RunPipeYielding(c1, c2, func() bool { return false }, 50*time.Millisecond, 0); err != nil {
		t.Fatalf("repair: %v: %s %s", err, e1.String(), e2.String())
	}
}

// packetsMD5 is the md5 of every packet's stream, pts, dts and flags, in
// file order.
func packetsMD5(t *testing.T, fp, path string) string {
	t.Helper()
	b, err := exec.Command(fp, "-v", "error", "-show_entries", "packet=stream_index,pts,dts,duration,flags", "-of", "csv", path).Output()
	if err != nil || len(b) == 0 {
		t.Fatalf("packets of %s: %v", path, err)
	}
	return fmt.Sprintf("%x", md5.Sum(b))
}

func frameMD5(t *testing.T, ff, path string) string {
	t.Helper()
	b, err := exec.Command(ff, "-v", "error", "-i", path, "-map", "0:v:0", "-f", "framemd5", "-").Output()
	if err != nil {
		t.Fatalf("framemd5 of %s: %v", path, err)
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

type probedStream struct {
	Index       int            `json:"index"`
	Type        string         `json:"codec_type"`
	Codec       string         `json:"codec_name"`
	Width       int            `json:"width"`
	Height      int            `json:"height"`
	Primaries   string         `json:"color_primaries"`
	Transfer    string         `json:"color_transfer"`
	Space       string         `json:"color_space"`
	Range       string         `json:"color_range"`
	SAR         string         `json:"sample_aspect_ratio"`
	FieldOrder  string         `json:"field_order"`
	RFrameRate  string         `json:"r_frame_rate"`
	AvgRate     string         `json:"avg_frame_rate"`
	Disposition map[string]int `json:"disposition"`
	Tags        map[string]string
	SideData    []struct {
		Type string `json:"side_data_type"`
	} `json:"side_data_list"`
}

// fields are what a repair must keep of a video stream, by name.
func (s probedStream) fields() map[string]string {
	return map[string]string{"width": strconv.Itoa(s.Width), "height": strconv.Itoa(s.Height),
		"color_primaries": s.Primaries, "color_transfer": s.Transfer, "color_space": s.Space, "color_range": s.Range,
		"sample_aspect_ratio": s.SAR, "field_order": s.FieldOrder, "r_frame_rate": s.RFrameRate,
		"disposition": DispositionArg(s.Disposition)}
}

// hdrSideData lists the mastering and light level side data of path's
// stream idx: in the container and in the first frame.
func hdrSideData(t *testing.T, fp, path string, idx int, st probedStream) string {
	t.Helper()
	var l []string
	for _, d := range st.SideData {
		if strings.Contains(d.Type, "Mastering") || strings.Contains(d.Type, "light level") {
			l = append(l, "stream:"+d.Type)
		}
	}
	b, err := exec.Command(fp, "-v", "error", "-select_streams", strconv.Itoa(idx), "-read_intervals", "%+#1",
		"-print_format", "json", "-show_frames", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		Frames []struct {
			SideData []struct {
				Type string `json:"side_data_type"`
			} `json:"side_data_list"`
		}
	}
	json.Unmarshal(b, &o)
	if len(o.Frames) > 0 {
		for _, d := range o.Frames[0].SideData {
			if strings.Contains(d.Type, "Mastering") || strings.Contains(d.Type, "light level") {
				l = append(l, "frame:"+d.Type)
			}
		}
	}
	return strings.Join(l, ", ")
}

// repairOf is the HEVCRepair of path's stream idx at its declared size,
// as the worker makes it.
func repairOf(st []probedStream, idx int, h HEVCHeaders) HEVCRepair {
	v := st[idx]
	return HEVCRepair{Index: idx, Width: v.Width, Height: v.Height, Disposition: DispositionArg(v.Disposition),
		Streams: len(st), AUD: h.AUD, Primaries: v.Primaries, Transfer: v.Transfer, Space: v.Space, Range: v.Range,
		SAR: v.SAR, FieldOrder: v.FieldOrder}
}

// showOf is ffprobe's json of path's format tags and chapters.
func showOf(t *testing.T, fp, path string) string {
	t.Helper()
	b, err := exec.Command(fp, "-v", "error", "-print_format", "json", "-show_entries", "format_tags", "-show_chapters", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func probeStreams(t *testing.T, fp, path string) []probedStream {
	t.Helper()
	b, err := exec.Command(fp, "-v", "error", "-print_format", "json", "-show_streams", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var o struct{ Streams []probedStream }
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	return o.Streams
}

// A real mismatch, made here as no Mesa is at hand: the same libx265 clip
// (its sets in-band too) cropped 8 rows, its stored sets taken from the one
// cropped 6 (the same length, so the bytes are swapped in place). The
// repair makes the stored sets the in-band ones and changes nothing else:
// the packets (stream, pts, dts, flags, in file order) and the decoded
// pictures are the same. The size given is the in-band one, the picture
// the stream shows; in the worker it is the declared one, which on a Mesa
// file is the size the encode was asked for.
func TestHEVCRepairIntegration(t *testing.T) {
	t.Parallel()
	ff, err1 := exec.LookPath("ffmpeg")
	fp, err2 := exec.LookPath("ffprobe")
	if err1 != nil || err2 != nil {
		t.Skip("no ffmpeg")
	}
	if exec.Command(ff, "-hide_banner", "-h", "encoder=libx265").Run() != nil {
		t.Skip("no libx265")
	}
	dir := t.TempDir()
	p := func(n string) string { return filepath.Join(dir, n) }
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(ff, append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(p("f.ttf"), []byte("not really a font"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("-f", "lavfi", "-i", "testsrc2=s=320x240:r=24:d=2", "-f", "lavfi", "-i", "sine=d=2",
		"-c:v", "libx265", "-x265-params", "log-level=error:bframes=3:repeat-headers=1", "-c:a", "aac", "-shortest",
		"-attach", p("f.ttf"), "-metadata:s:2", "mimetype=application/x-truetype-font", "-metadata:s:2", "filename=f.ttf",
		"-metadata:s:a:0", "language=rus", "-metadata", "title=A film",
		"-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709", "-color_range", "tv", "-aspect", "16:9",
		p("base0.mkv"))
	// a chapter
	if err := os.WriteFile(p("ch.txt"), []byte(";FFMETADATA1\ntitle=A film\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1000\ntitle=One\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("-i", p("base0.mkv"), "-i", p("ch.txt"), "-map", "0", "-map_chapters", "1", "-c", "copy", p("base.mkv"))
	run("-i", p("base.mkv"), "-map", "0", "-c", "copy", "-bsf:v", "hevc_metadata=crop_bottom=8", p("p8.mkv"))
	run("-i", p("base.mkv"), "-map", "0", "-c", "copy", "-bsf:v", "hevc_metadata=crop_bottom=6", p("p6.mkv"))
	a, _ := os.ReadFile(p("p8.mkv"))
	c, _ := os.ReadFile(p("p6.mkv"))
	sa, la, ok1 := matroskaCodecPrivate(a)
	sc, lc, ok2 := matroskaCodecPrivate(c)
	if !ok1 || !ok2 || la != lc {
		t.Skipf("cannot swap the stored sets (%v %v %d %d)", ok1, ok2, la, lc)
	}
	mis := slices.Concat(a[:sa], c[sc:sc+lc], a[sa+la:])
	if err := os.WriteFile(p("mis.mkv"), mis, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	runFF := ffmpegRun(ff)
	if h, err := HEVCParamSetsMatch(ctx, runFF, p("p8.mkv"), 0); err != nil || h != (HEVCHeaders{InBand: true, Match: true}) {
		t.Fatalf("p8: %+v %v", h, err)
	}
	h, err := HEVCParamSetsMatch(ctx, runFF, p("mis.mkv"), 0)
	if err != nil || h != (HEVCHeaders{InBand: true}) {
		t.Fatalf("crafted mismatch: %+v %v", h, err)
	}
	before := probeStreams(t, fp, p("mis.mkv"))
	r := repairOf(before, 0, h)
	r.Width, r.Height = 320, 232
	repairFile(t, ff, p("mis.mkv"), p("fixed.mkv"), r)
	if h, err := HEVCParamSetsMatch(ctx, runFF, p("fixed.mkv"), 0); err != nil || h != (HEVCHeaders{InBand: true, Match: true}) {
		t.Fatalf("repaired: %+v %v", h, err)
	}
	if a, b := packetsMD5(t, fp, p("mis.mkv")), packetsMD5(t, fp, p("fixed.mkv")); a != b {
		t.Errorf("packets differ: %s %s", a, b)
	}
	if a, b := frameMD5(t, ff, p("mis.mkv")), frameMD5(t, ff, p("fixed.mkv")); a != b {
		t.Errorf("pictures differ")
	}
	after := probeStreams(t, fp, p("fixed.mkv"))
	if len(after) != len(before) {
		t.Fatalf("%d streams, want %d", len(after), len(before))
	}
	for i := range before {
		b, a := before[i], after[i]
		if a.Type != b.Type || a.Codec != b.Codec || !maps(a.Disposition, b.Disposition) || !tagsKept(b.Tags, a.Tags) {
			t.Errorf("stream %d: %+v, was %+v", i, a, b)
		}
	}
	// the crafted stored size (234) was wrong; the rest of the picture's
	// fields are kept, the declared colour and aspect among them
	wantF := before[0].fields()
	wantF["height"] = "232"
	if got := after[0].fields(); !maps(got, wantF) {
		t.Errorf("video fields %v, want %v", got, wantF)
	}
	if before[0].Space != "bt709" || before[0].Range != "tv" || before[0].SAR != "4:3" {
		t.Errorf("the clip's colour is not declared: %+v", before[0])
	}
	if a, b := showOf(t, fp, p("mis.mkv")), showOf(t, fp, p("fixed.mkv")); a != b || !strings.Contains(a, "One") {
		t.Errorf("tags or chapters differ:\n%s\n%s", a, b)
	}
}

// tagsKept: every tag but the muxer's own DURATION and ENCODER is kept.
func tagsKept(was, now map[string]string) bool {
	clean := func(m map[string]string) map[string]string {
		c := map[string]string{}
		for k, v := range m {
			if k != "DURATION" && k != "ENCODER" {
				c[k] = v
			}
		}
		return c
	}
	return maps(clean(was), clean(now))
}

func maps[V comparable](a, b map[string]V) bool {
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return len(a) == len(b)
}

// HEVCFIX_SAMPLE names a real file whose stored sets differ (an AMD VAAPI
// encode): the repair at its declared size, carrying the fields it
// declares, must make them match, keep every packet's timestamps and flags
// and every field of the picture, and keep its HDR metadata in the
// container or the first frame's SEI. The fields are logged before and
// after.
func TestHEVCRepairRealSample(t *testing.T) {
	t.Parallel()
	in := os.Getenv("HEVCFIX_SAMPLE")
	if in == "" {
		t.Skip("HEVCFIX_SAMPLE not set")
	}
	ff, _ := exec.LookPath("ffmpeg")
	fp, _ := exec.LookPath("ffprobe")
	ctx := context.Background()
	st := probeStreams(t, fp, in)
	idx := -1
	for i, s := range st {
		if s.Codec == "hevc" && s.Disposition["attached_pic"] == 0 {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatal("no hevc stream")
	}
	h, err := HEVCParamSetsMatch(ctx, ffmpegRun(ff), in, idx)
	hdrBefore := hdrSideData(t, fp, in, idx, st[idx])
	t.Logf("before: %+v %v\n  fields %v\n  hdr [%s]", h, err, st[idx].fields(), hdrBefore)
	if err != nil || !h.InBand || h.Match {
		t.Fatal("not a mismatched sample")
	}
	out := filepath.Join(t.TempDir(), "fixed.mkv")
	if keep := os.Getenv("HEVCFIX_KEEP"); keep != "" {
		out = keep
	}
	r := repairOf(st, idx, h)
	enc, _, _ := HEVCRepairArgs(in, out, r)
	t.Logf("writer bsf: %s", argValue(enc, "-bsf:v"))
	repairFile(t, ff, in, out, r)
	if h, err := HEVCParamSetsMatch(ctx, ffmpegRun(ff), out, idx); err != nil || !h.Match {
		t.Fatalf("repaired: %+v %v", h, err)
	}
	if a, b := packetsMD5(t, fp, in), packetsMD5(t, fp, out); a != b {
		t.Errorf("packets differ")
	}
	after := probeStreams(t, fp, out)
	hdrAfter := hdrSideData(t, fp, out, idx, after[idx])
	t.Logf("after:\n  fields %v\n  hdr [%s]", after[idx].fields(), hdrAfter)
	if !maps(st[idx].fields(), after[idx].fields()) || len(after) != len(st) {
		t.Errorf("fields changed")
	}
	for _, kind := range []string{"Mastering", "light level"} {
		if strings.Contains(hdrBefore, kind) && !strings.Contains(hdrAfter, kind) {
			t.Errorf("%s lost", kind)
		}
	}
}
