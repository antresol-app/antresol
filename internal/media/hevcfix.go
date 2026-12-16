package media

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The HEVC parameter sets a file stores (Matroska CodecPrivate, MP4 hvcC)
// must be the ones its stream carries in-band. AMD's VAAPI encoder (Mesa
// radeonsi) writes its own VPS/SPS/PPS into the stream (a coded height of
// 1088 rows with no conformance window, other PPS flags) while ffmpeg stores
// the ones it built itself: Apple's decoder refuses such a file outright
// («Cannot Decode», -12137), and a remux to MPEG-TS breaks every decoder.
// HEVCParamSetsMatch finds such a file, HEVCRepairArgs rebuilds it without
// a re-encode: the stored sets are made from the in-band ones, cropped to
// the size the file declares.

// HEVCHeaders is what HEVCParamSetsMatch saw of a stream's first packet.
// InBand: the packet carries a VPS, an SPS or a PPS (libx265 stores them
// only, hevc_vaapi does both). Match: for each of the three kinds, the sets
// the packet carries are the stored ones (each told by its whole syntax, as
// a set: hvcC groups them by kind, and a set may be repeated). AUD: the
// packet starts with an access unit delimiter (hevc_vaapi writes none).
type HEVCHeaders struct {
	InBand, Match, AUD bool
}

// FFmpegRun runs ffmpeg with args and returns what it wrote on stderr. The
// caller says how: the priority, a time limit, a fake in tests.
type FFmpegRun func(ctx context.Context, args []string) (stderr []byte, err error)

// HEVCTraceArgs is the ffmpeg command line (without the binary name) that
// prints, on stderr, the syntax of the stored parameter sets of path's
// stream (its ffprobe index) and of the stream's first packet.
func HEVCTraceArgs(path string, stream int) ([]string, error) {
	opts, in, err := InputArgs(path)
	if err != nil {
		return nil, err
	}
	a := append([]string{"-hide_banner", "-nostdin", "-v", "info"}, opts...)
	return append(a, "-i", in, "-map", "0:"+strconv.Itoa(stream), "-frames:v", "1", "-c", "copy",
		"-bsf:v", "trace_headers", "-f", "null", "-"), nil
}

// HEVCParamSetsMatch looks at the stored parameter sets of path's stream
// (its ffprobe index, an HEVC stream) and at the ones in its first packet,
// running ffmpeg through run.
func HEVCParamSetsMatch(ctx context.Context, run FFmpegRun, path string, stream int) (HEVCHeaders, error) {
	args, err := HEVCTraceArgs(path, stream)
	if err != nil {
		return HEVCHeaders{}, err
	}
	out, err := run(ctx, args)
	if err != nil {
		return HEVCHeaders{}, err
	}
	if !bytes.Contains(out, []byte("] Extradata")) && !bytes.Contains(out, []byte("] Packet:")) {
		return HEVCHeaders{}, fmt.Errorf("hevc headers: ffmpeg printed no trace")
	}
	return ParseHEVCTrace(out), nil
}

var traceLine = regexp.MustCompile(`^\[trace_headers @ (?:0x)?[0-9a-fA-F]+\] (.*)$`)

// paramSetKinds are the units compared, by the name trace_headers gives them.
var paramSetKinds = []string{"Video Parameter Set", "Sequence Parameter Set", "Picture Parameter Set"}

// ParseHEVCTrace reads trace_headers' output (HEVCTraceArgs): the block
// after "Extradata" is the stored sets, the one after the first "Packet:"
// up to its slice header the in-band units. A unit starts at a line that is
// not a field (a field line starts with its bit position) and holds the
// field lines that follow it.
func ParseHEVCTrace(out []byte) HEVCHeaders {
	type unit struct {
		kind string
		body strings.Builder
	}
	var stored, inband []*unit
	section := "" // "extradata", "packet", "" (outside)
	packets := 0
	var cur *unit
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		m := traceLine.FindStringSubmatch(strings.TrimRight(sc.Text(), "\r"))
		if m == nil {
			continue
		}
		line := m[1]
		switch {
		case line == "Extradata":
			section, cur = "extradata", nil
			continue
		case strings.HasPrefix(line, "Packet:"):
			packets++
			section, cur = "", nil
			if packets == 1 {
				section = "packet"
			}
			continue
		}
		if section == "" {
			continue
		}
		if t := strings.TrimLeft(line, " "); t != "" && t[0] >= '0' && t[0] <= '9' {
			if cur != nil {
				cur.body.WriteString(line)
				cur.body.WriteByte('\n')
			}
			continue
		}
		if line == "Slice Segment Header" {
			section, cur = "", nil
			continue
		}
		cur = &unit{kind: line}
		if section == "extradata" {
			stored = append(stored, cur)
		} else {
			inband = append(inband, cur)
		}
	}
	sets := func(us []*unit, kind string) []string {
		var s []string
		for _, u := range us {
			if u.kind == kind {
				s = append(s, u.body.String())
			}
		}
		slices.Sort(s)
		return slices.Compact(s)
	}
	h := HEVCHeaders{Match: true}
	for _, u := range inband {
		if u.kind == "Access Unit Delimiter" {
			h.AUD = true
		}
		if slices.Contains(paramSetKinds, u.kind) {
			h.InBand = true
		}
	}
	if !h.InBand {
		return h
	}
	for _, k := range paramSetKinds {
		if !slices.Equal(sets(stored, k), sets(inband, k)) {
			h.Match = false
		}
	}
	return h
}

// HEVCRepair is what HEVCRepairArgs needs to know of the file: Index the
// HEVC stream's ffprobe index, Width and Height the size the file declares
// for it (ffprobe's width and height: the conformance window is computed
// from them), Disposition the stream's own (ffmpeg's -disposition value,
// "0" for none: the stream comes from the MPEG-TS, which has none), Streams
// how many streams the file has, AUD whether the stream has access unit
// delimiters of its own (HEVCHeaders.AUD: the MPEG-TS adds them, and they
// are taken out again only when the stream had none).
type HEVCRepair struct {
	Index, Width, Height int
	Disposition          string
	Streams              int
	AUD                  bool
}

// HEVCRepairArgs are the two ffmpeg command lines (without the binary name)
// that copy in to out, a Matroska file, with the stored parameter sets of
// the stream r.Index made from its in-band ones: enc writes the stream to
// stdout as MPEG-TS, which keeps no stored sets, with its in-band SPS
// cropped to r.Width×r.Height; mux reads that from stdin (pipe enc's
// stdout to it) and copies it in place of the stream, every other stream,
// tag and chapter coming from in as they are, in the same order. The
// pictures and every packet's timestamps and flags stay as they were.
//
// Both keep the input's timestamps (-copyts: a file that does not start at
// 0 would have its picture moved against the sound), and the MPEG-TS has
// them 10 s later (it holds no negative ones, which B-frames have). The
// output keeps them as they are (no shift of a negative start). Each
// stream is mapped by its index, as the optimizer's own command (-map 0)
// does: a cover picture the demuxer presents as a video stream stays one,
// and an attachment stays an attachment. Every per-stream option names the
// stream by its output index, which is its index in in.
func HEVCRepairArgs(in, out string, r HEVCRepair) (enc, mux []string, err error) {
	if r.Width <= 0 || r.Height <= 0 {
		return nil, nil, fmt.Errorf("hevc repair: size %dx%d", r.Width, r.Height)
	}
	if r.Index < 0 || r.Index >= r.Streams {
		return nil, nil, fmt.Errorf("hevc repair: stream %d of %d", r.Index, r.Streams)
	}
	if r.Disposition == "" {
		r.Disposition = "0"
	}
	opts, operand, err := InputArgs(in)
	if err != nil {
		return nil, nil, err
	}
	base := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	enc = append(append(slices.Clone(base), "-copyts"), opts...)
	enc = append(enc, "-i", operand, "-map", "0:"+strconv.Itoa(r.Index), "-c", "copy",
		"-bsf:v", fmt.Sprintf("hevc_metadata=width=%d:height=%d", r.Width, r.Height),
		"-output_ts_offset", "10", "-f", "mpegts", "-mpegts_copyts", "1", "pipe:1")

	mux = append(slices.Clone(base), "-y", "-copyts", "-itsoffset", "-10", "-f", "mpegts", "-i", "pipe:0")
	mux = append(mux, opts...)
	mux = append(mux, "-i", operand)
	for i := 0; i < r.Streams; i++ {
		if i == r.Index {
			mux = append(mux, "-map", "0:v:0")
		} else {
			mux = append(mux, "-map", "1:"+strconv.Itoa(i))
		}
	}
	mux = append(mux, "-map_metadata", "1")
	for i := 0; i < r.Streams; i++ {
		s := strconv.Itoa(i)
		mux = append(mux, "-map_metadata:s:"+s, "1:s:"+s)
	}
	v := ":" + strconv.Itoa(r.Index)
	mux = append(mux, "-map_chapters", "1", "-c", "copy")
	if !r.AUD {
		mux = append(mux, "-bsf"+v, "filter_units=remove_types=35")
	}
	mux = append(mux, "-disposition"+v, r.Disposition, "-field_order"+v, "progressive",
		"-avoid_negative_ts", "disabled", "-max_muxing_queue_size", "4096", "-f", "matroska", out)
	return enc, mux, nil
}

// DispositionArg is ffmpeg's -disposition value of the flags ffprobe lists
// for a stream (its "disposition" object): the set ones joined by "+" in
// name order, "0" when none is.
func DispositionArg(flags map[string]int) string {
	var on []string
	for k, v := range flags {
		if v != 0 {
			on = append(on, k)
		}
	}
	if len(on) == 0 {
		return "0"
	}
	slices.Sort(on)
	return strings.Join(on, "+")
}
