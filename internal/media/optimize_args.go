package media

import (
	"fmt"
	"slices"
	"strconv"
)

// OptimizeEncoder is the encoder the media optimizer re-encodes video with:
// Mode HWQSV or HWVAAPI for a GPU whose HEVC encoder works, "" for libx265
// on the CPU. Device is the VA-API render node. Quality is the quality rate
// control the encoder opened at ResolveHW (RateCQP, RateICQ; RateCRF for the
// CPU), "" when the GPU's encoder opened in none: QualityMode says what to
// encode it at then.
type OptimizeEncoder struct {
	Mode    string
	Device  string
	Quality string
}

// The rate controls of an encode (RateControl.Mode, OptimizeEncoder.Quality).
const (
	RateVBR = "vbr" // a target bit rate with a ceiling
	RateCQP = "cqp" // a constant quantiser (VA-API, QSV)
	RateICQ = "icq" // a constant quality (QSV)
	RateCRF = "crf" // a constant rate factor (libx265)
)

// QualityMode is the rate control to encode at a quality parameter with this
// encoder: libx265's CRF on the CPU, the mode the GPU's encoder opened in
// else, and RateVBR when it opened in none (only a bit rate is steerable).
func (e OptimizeEncoder) QualityMode() string {
	if e.Mode != HWQSV && e.Mode != HWVAAPI {
		return RateCRF
	}
	if e.Quality == "" {
		return RateVBR
	}
	return e.Quality
}

// OptimizeEncoder is the encoder for a re-encode now: the resolved GPU when
// its HEVC encoder passed the test encode, else the CPU. NVENC and
// VideoToolbox are left out on purpose: the arguments of those two were
// never tried against a remux-sized source; the encoders in use are QSV
// and VAAPI on Intel GPUs, and the CPU.
func (a *Accel) OptimizeEncoder() OptimizeEncoder {
	_, st := a.State()
	if st.HEVC {
		switch st.Mode {
		case HWQSV:
			return OptimizeEncoder{Mode: HWQSV, Quality: st.HEVCQuality}
		case HWVAAPI:
			return OptimizeEncoder{Mode: HWVAAPI, Device: st.Device, Quality: st.HEVCQuality}
		}
	}
	return OptimizeEncoder{Quality: RateCRF}
}

// OptimizeVideo describes one video re-encode: Index is the ffprobe index of
// the main video stream (a cover picture may come before it), Src what it
// is now, OutHeight and Rate what it becomes, MovTextSubs the indices of the
// mov_text subtitles, which Matroska cannot hold as they are.
// DataStreams are the indices of the file's data streams, which the command
// leaves out: every stream after one has an output index lower by one.
//
// CropRight and CropBottom are the pixels an encoder that pads the picture to
// its block size (VA-API on AMD: 1088 rows for 1080) adds on the right and at
// the bottom: the encoded stream is told to crop them off again. Both 0: no
// crop.
//
// Audio, when given, is every audio stream of the file in input order with
// what becomes of it (a nil list copies them all): a stream may be copied,
// re-encoded to E-AC-3 or left out, which also lowers the output index of
// every stream after it.
type OptimizeVideo struct {
	Index, OutHeight int
	Rate             RateControl
	CropRight        int
	CropBottom       int
	Src              VideoStream
	MovTextSubs      []int
	DataStreams      []int
	Audio            []OptimizeAudio
	// Langs are the languages to write on output streams, by input index:
	// what an admin stated for tracks the file does not say it of. The output
	// replaces the file, so it must say them itself.
	Langs map[int]string
}

// RateControl is how the encoder spends bits: Mode RateVBR aims at Bitrate
// (bit/s) under a ceiling of MaxRate (0: half as much again), RateCQP,
// RateICQ and RateCRF encode at the quality parameter Value, 1 to 51 (the
// lower, the better and the larger). The modes an encoder takes are
// OptimizeEncoder.Quality's. The zero Mode is RateVBR.
type RateControl struct {
	Mode             string
	Value            int
	Bitrate, MaxRate int64
}

// maxQuality is the highest quality parameter of the HEVC encoders.
const maxQuality = 51

// rateArgs are the rate options of the encoded stream, named by idx (":" and
// its output index): the mode the encoder takes with its own spelling, and
// nothing else (a quality mode gets no bit rate to hold it back).
func (r RateControl) rateArgs(enc OptimizeEncoder, idx string) ([]string, error) {
	mode := r.Mode
	if mode == "" {
		mode = RateVBR
	}
	if mode == RateVBR {
		if r.Bitrate <= 0 {
			return nil, fmt.Errorf("optimize: bitrate %d", r.Bitrate)
		}
		maxrate := r.MaxRate
		if maxrate <= 0 {
			maxrate = r.Bitrate * 3 / 2
		}
		rate := []string{"-b" + idx, strconv.FormatInt(r.Bitrate, 10), "-maxrate" + idx, strconv.FormatInt(maxrate, 10),
			"-bufsize" + idx, strconv.FormatInt(2*maxrate, 10)}
		if enc.Mode == HWVAAPI {
			rate = append([]string{"-rc_mode", "VBR"}, rate...)
		}
		return rate, nil
	}
	if r.Value < 1 || r.Value > maxQuality {
		return nil, fmt.Errorf("optimize: %s quality %d", mode, r.Value)
	}
	q := strconv.Itoa(r.Value)
	switch {
	case mode == RateCQP && enc.Mode == HWVAAPI:
		return []string{"-rc_mode", "CQP", "-qp" + idx, q}, nil
	case mode == RateCQP && enc.Mode == HWQSV:
		return []string{"-q" + idx, q}, nil
	case mode == RateICQ && enc.Mode == HWQSV:
		return []string{"-global_quality" + idx, q}, nil
	case mode == RateCRF && enc.Mode != HWQSV && enc.Mode != HWVAAPI:
		return []string{"-crf" + idx, q}, nil
	}
	return nil, fmt.Errorf("optimize: the %s encoder has no %s rate control", HWName(enc.Mode), mode)
}

// The fates of an audio stream (OptimizeAudio.Action).
const (
	AudioCopy   = "copy"
	AudioEncode = "encode"
	AudioDrop   = "drop"
)

// OptimizeAudio is one audio stream of a video the optimizer writes again:
// Index is its ffprobe index, Action what becomes of it. An encoded one
// becomes E-AC-3 at Bitrate (bit/s), mixed down to Channels (0: as it is)
// and resampled to SampleRate (0: as it is).
type OptimizeAudio struct {
	Index      int
	Action     string
	Bitrate    int64
	Channels   int
	SampleRate int
}

// dropped reports whether the input stream i is left out of the output: a
// data stream (-map -0:d), or an audio stream whose action is drop.
func (v OptimizeVideo) dropped(i int) bool {
	if slices.Contains(v.DataStreams, i) {
		return true
	}
	for _, a := range v.Audio {
		if a.Index == i {
			return a.Action == AudioDrop
		}
	}
	return false
}

// outIndex is the output index of the input stream i: ffmpeg numbers the
// streams it writes, and the ones left out (dropped) are not among them.
func (v OptimizeVideo) outIndex(i int) int {
	n := i
	for j := 0; j < i; j++ {
		if v.dropped(j) {
			n--
		}
	}
	return n
}

// statsTags are the Matroska statistics tags a muxer writes for a stream
// (mkvmerge names them with the -eng suffix): ffmpeg copies a source
// stream's tags onto the stream it encodes from it, where these would be
// the source's numbers, so an encoded stream gets them cleared.
var statsTags = []string{"BPS", "NUMBER_OF_BYTES", "NUMBER_OF_FRAMES",
	"_STATISTICS_TAGS", "_STATISTICS_WRITING_APP", "_STATISTICS_WRITING_DATE_UTC"}

// audioArgs are the options that leave out and re-encode the audio streams
// of v.Audio: a -map that removes each dropped one (they follow -map 0),
// and the codec options of each encoded one, named by its place among the
// output's audio streams (a:N).
func (v OptimizeVideo) audioArgs() (maps, opts []string, err error) {
	n := 0
	for _, a := range v.Audio {
		switch a.Action {
		case AudioDrop:
			maps = append(maps, "-map", "-0:"+strconv.Itoa(a.Index))
			continue
		case AudioEncode:
			if a.Bitrate <= 0 {
				return nil, nil, fmt.Errorf("optimize: audio stream %d: bitrate %d", a.Index, a.Bitrate)
			}
			sp := ":a:" + strconv.Itoa(n)
			opts = append(opts, "-c"+sp, "eac3", "-b"+sp, strconv.FormatInt(a.Bitrate, 10))
			if a.Channels > 0 {
				opts = append(opts, "-ac"+sp, strconv.Itoa(a.Channels))
			}
			if a.SampleRate > 0 {
				opts = append(opts, "-ar"+sp, strconv.Itoa(a.SampleRate))
			}
			for _, t := range statsTags {
				opts = append(opts, "-metadata:s"+sp, t+"=", "-metadata:s"+sp, t+"-eng=")
			}
		case AudioCopy:
		default:
			return nil, nil, fmt.Errorf("optimize: audio stream %d: action %q", a.Index, a.Action)
		}
		n++
	}
	return maps, opts, nil
}

// optimizeTail are the options every Matroska output of the optimizer ends
// with: the mov_text subtitles made SubRip, the file's tags and chapters
// kept, the progress to stdout.
func (v OptimizeVideo) optimizeTail(out string) []string {
	var a []string
	for _, i := range v.MovTextSubs {
		a = append(a, "-c:"+strconv.Itoa(v.outIndex(i)), "srt")
	}
	langs := make([]int, 0, len(v.Langs))
	for i := range v.Langs {
		langs = append(langs, i)
	}
	slices.Sort(langs)
	for _, i := range langs {
		if !v.dropped(i) {
			a = append(a, "-metadata:s:"+strconv.Itoa(v.outIndex(i)), "language="+v.Langs[i])
		}
	}
	return append(a, "-map_metadata", "0", "-map_chapters", "0", "-max_muxing_queue_size", "4096",
		"-f", "matroska", "-progress", "pipe:1", "-nostats", out)
}

// OptimizeRemuxArgs assembles the ffmpeg command line (without the binary
// name) that copies in to out, a Matroska file, with only its audio
// changed as v.Audio says: the picture, the subtitles, the other audio
// streams, the tags, dispositions and chapters are copied as they are, in
// the same order. Only v.Audio, v.DataStreams and v.MovTextSubs are read.
func OptimizeRemuxArgs(in, out string, v OptimizeVideo) ([]string, error) {
	opts, operand, err := InputArgs(in)
	if err != nil {
		return nil, err
	}
	maps, aopts, err := v.audioArgs()
	if err != nil {
		return nil, err
	}
	a := append(optimizeBase(), opts...)
	a = append(a, "-i", operand, "-map", "0", "-map", "-0:d")
	a = append(a, maps...)
	a = append(a, "-c", "copy")
	a = append(a, aopts...)
	return append(a, v.optimizeTail(out)...), nil
}

// tenBit: the source is deeper than 8 bits, SDR or HDR. It is encoded as
// Main10 either way, since 8 bits of a gradient band at HEVC's bitrates.
func (v VideoStream) tenBit() bool {
	return v.BitDepth >= 10 || bitDepth("", v.PixFmt) >= 10
}

// optimizeBase are the options every optimizer command starts with.
func optimizeBase() []string {
	return []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
}

// videoEncode is the video part of an optimizer command, whatever else the
// command writes: Pre the options before the input (the hardware devices and
// the hardware decoder), Codec the encoder and its rate control, Post the
// rest of the encoded stream's options.
type videoEncode struct {
	Pre, Codec, Post []string
}

// videoEncode assembles the encode of the main video stream, which is the
// output stream outIdx: the filters, the encoder and its rate control, the
// time base, the profile and the colour, the crop of a padded picture. The
// full command and the probe encode of a window both take it from here, so
// they cannot drift apart, but for one thing: a window (window set, its
// input cut with -ss) is never decoded by QSV.
//
// The QSV decoder (h264_qsv through -hwaccel qsv, ffmpeg 7.1, Alder Lake)
// gives the frames after an input seek the wrong timestamps: on an H.264
// BDRip with two B-frames of delay every frame came out five frames late
// (the picture of 600.04 s stamped 600.24 s), so the probe encode of a
// window held the window shifted by 200 ms and measured SSIM .72-.79 at
// QP16 against the source's frames (2026-12-16, job 82). Decoded from the
// file's start, as the full command does, the frames are right, and VA-API's
// decoder is right after a seek too. So a QSV window is decoded on the CPU
// (the same pixels: decoding is exact) and the encoder takes the frames as
// they are, or, when the picture is resized, they go up to the GPU and
// VA-API scales them as in the full command (qsvScale).
func (v OptimizeVideo) videoEncode(enc OptimizeEncoder, outIdx int, window bool) (videoEncode, error) {
	src := v.Src
	deep := src.tenBit()
	h := v.OutHeight &^ 1 // encoders need even dimensions; 0 keeps the size
	// Every option names the encoded stream by its output index: the cover
	// picture is a video stream too, and ffmpeg refuses a filter on a stream
	// that is copied.
	n := strconv.Itoa(outIdx)
	idx := ":" + n
	rate, err := v.Rate.rateArgs(enc, idx)
	if err != nil {
		return videoEncode{}, err
	}
	codec := "-c" + idx

	var e videoEncode
	var vf string
	switch enc.Mode {
	case HWQSV:
		// the CPU's frames are p010le, the GPU's p010: same layout
		pix := "nv12"
		if deep {
			pix = "p010le"
		}
		vf = scaleFilter(h, pix)
		switch {
		case window && qsvDecodable(src.Codec, src.PixFmt) && qsvResizes(h, src.Height):
			// decoded on the CPU, scaled by VA-API on the iGPU
			e.Pre = append(e.Pre, qsvVAAPIDevices()...)
			vf = scaleFilter(0, pix) + ",hwupload=extra_hw_frames=16," + qsvScale(h, pix)
		case window && qsvDecodable(src.Codec, src.PixFmt):
			// decoded on the CPU, the encoder uploads the frames itself
			vf = scaleFilter(0, pix)
		case qsvDecodable(src.Codec, src.PixFmt):
			// the frames stay on the iGPU: VA-API scales them there, or
			// with no resize to do there is no filter at all (qsvFrames)
			if qsvResizes(h, src.Height) {
				e.Pre = append(e.Pre, qsvVAAPIDevices()...)
			}
			e.Pre = append(e.Pre, "-hwaccel", "qsv", "-hwaccel_output_format", "qsv")
			vf = qsvFrames(h, src.Height, deep, pix)
		}
		e.Codec = []string{codec, "hevc_qsv"}
		// Alder Lake + iHD only opens the encoder in low-power (VDEnc)
		// mode, and ICQ (-global_quality) fails there; which quality mode
		// the machine's encoder opens is what ResolveHW asked it
		// (OptimizeEncoder.Quality).
		if encLowPower("hevc_qsv") {
			e.Codec = append(e.Codec, "-low_power", "1")
		}
		e.Codec = append(e.Codec, "-preset", "medium")
		e.Codec = append(e.Codec, rate...)
	case HWVAAPI:
		dev := enc.Device
		if dev == "" {
			dev = vaapiDevice()
		}
		pix, swPix := "nv12", "nv12"
		if deep {
			pix, swPix = "p010", "p010le"
		}
		if vaapiDecodable(src.Codec, src.PixFmt) {
			e.Pre = append(e.Pre, "-hwaccel", "vaapi", "-hwaccel_device", dev, "-hwaccel_output_format", "vaapi")
			vf = "scale_vaapi=format=" + pix
			if h > 0 {
				vf = "scale_vaapi=w=-2:h=" + strconv.Itoa(h) + ":format=" + pix
			}
		} else {
			e.Pre = append(e.Pre, "-init_hw_device", "vaapi=va:"+dev, "-filter_hw_device", "va")
			vf = scaleFilter(h, swPix) + ",hwupload"
		}
		e.Codec = []string{codec, "hevc_vaapi"}
		if encLowPower("hevc_vaapi") {
			e.Codec = append(e.Codec, "-low_power", "1")
		}
		e.Codec = append(e.Codec, rate...)
	default:
		pix := "yuv420p"
		if deep {
			pix = "yuv420p10le"
		}
		vf = scaleFilter(h, pix)
		e.Codec = append([]string{codec, "libx265", "-preset", "medium"}, rate...)
	}
	if vf != "" {
		e.Post = append(e.Post, "-filter"+idx, vf)
	}
	// Passthrough keeps every frame at its own time, and the encoder's time
	// base must be fine enough to hold it (encTimeBase): by every encoder,
	// the CPU's included (a 29.97 segment among 23.976 ones shares ticks of
	// 1/frame_rate in libx265's output too).
	e.Post = append(e.Post, "-fps_mode"+idx, "passthrough")
	e.Post = append(e.Post, encTimeBaseArgs(n)...)
	if deep {
		e.Post = append(e.Post, "-profile"+idx, "main10")
	}
	if src.HDR {
		// the encoder must not guess the picture's colour: HDR is
		// BT.2020 with the source's transfer
		e.Post = append(e.Post, "-color_primaries"+idx, "bt2020", "-color_trc"+idx, src.HDRTransfer(), "-colorspace"+idx, "bt2020nc")
	}
	if v.CropRight > 0 || v.CropBottom > 0 {
		// the encoder padded the picture: the parameter sets of the encoded
		// stream say how much to crop (-bsf names the stream by its output
		// index, as every option here, not by its place among the video
		// streams)
		e.Post = append(e.Post, "-bsf"+idx, fmt.Sprintf("hevc_metadata=crop_right=%d:crop_bottom=%d", v.CropRight, v.CropBottom))
	}
	return e, nil
}

// OptimizeVideoArgs assembles the ffmpeg command line (without the binary
// name) that copies in to out, a Matroska file, with the main video stream
// re-encoded to HEVC, and the audio streams as v.Audio says. Everything else
// is copied as it is, in the same order, so the stream indices that other
// tables key on stay valid (but for the audio streams v.Audio leaves out). The progress
// goes to stdout.
func OptimizeVideoArgs(in, out string, v OptimizeVideo, enc OptimizeEncoder) ([]string, error) {
	opts, operand, err := InputArgs(in)
	if err != nil {
		return nil, err
	}
	ve, err := v.videoEncode(enc, v.outIndex(v.Index), false)
	if err != nil {
		return nil, err
	}
	maps, aopts, err := v.audioArgs()
	if err != nil {
		return nil, err
	}
	a := append(optimizeBase(), ve.Pre...)
	a = append(a, opts...)
	a = append(a, "-i", operand, "-map", "0", "-map", "-0:d")
	a = append(a, maps...)
	a = append(a, "-c", "copy")
	a = append(a, ve.Codec...)
	a = append(a, aopts...)
	a = append(a, ve.Post...)
	return append(a, v.optimizeTail(out)...), nil
}

// OptimizeWindowArgs assembles the ffmpeg command line (without the binary
// name) of a probe encode: the window of the main video stream that starts
// startMs into the file and lasts durMs, encoded to out, a Matroska file, as
// OptimizeVideoArgs would encode it (the same filters, profile, colour,
// rate control and crop), and nothing else: no audio, subtitles or data.
// One difference: on QSV the window is decoded on the CPU (videoEncode: the
// QSV decoder misplaces the frames after a seek).
func OptimizeWindowArgs(in, out string, startMs, durMs int64, v OptimizeVideo, enc OptimizeEncoder) ([]string, error) {
	opts, operand, err := InputArgs(in)
	if err != nil {
		return nil, err
	}
	if startMs < 0 || durMs <= 0 {
		return nil, fmt.Errorf("optimize: window %d ms for %d ms", startMs, durMs)
	}
	ve, err := v.videoEncode(enc, 0, true) // the only stream of the output
	if err != nil {
		return nil, err
	}
	a := append(optimizeBase(), ve.Pre...)
	a = append(a, opts...)
	a = append(a, "-ss", msSeconds(startMs), "-t", msSeconds(durMs), "-i", operand,
		"-map", "0:"+strconv.Itoa(v.Index), "-an", "-sn", "-dn")
	a = append(a, ve.Codec...)
	a = append(a, ve.Post...)
	return append(a, "-max_muxing_queue_size", "4096", "-f", "matroska", out), nil
}

// OptimizeAudioArgs assembles the ffmpeg command line (without the binary
// name) that turns the lossless music file in into the MP3 out: mp3 is 320
// (constant), v0 (VBR) or 256. The first audio stream and the cover picture
// come along, the tags (ReplayGain among them) are copied, a rate above
// 48 kHz is brought down to it, and more than two channels are mixed down
// to stereo, the most libmp3lame takes.
func OptimizeAudioArgs(in, out string, srcRate, srcChannels int, mp3 string) ([]string, error) {
	opts, operand, err := InputArgs(in)
	if err != nil {
		return nil, err
	}
	var q []string
	switch mp3 {
	case "320", "256":
		q = []string{"-b:a", mp3 + "k"}
	case "v0":
		q = []string{"-q:a", "0"}
	default:
		return nil, fmt.Errorf("optimize: mp3 %q is not 320, v0 or 256", mp3)
	}
	a := append(optimizeBase(), opts...)
	a = append(a, "-i", operand, "-map", "0:a:0", "-map", "0:v?", "-c:v", "copy", "-c:a", "libmp3lame")
	a = append(a, q...)
	if srcRate > 48000 {
		a = append(a, "-ar", "48000")
	}
	if srcChannels > 2 {
		a = append(a, "-ac", "2")
	}
	return append(a, "-map_metadata", "0", "-id3v2_version", "3", "-f", "mp3", "-progress", "pipe:1", "-nostats", out), nil
}
