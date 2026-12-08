package media

import (
	"fmt"
	"strconv"
)

// OptimizeEncoder is the encoder the media optimizer re-encodes video with:
// Mode HWQSV or HWVAAPI for a GPU whose HEVC encoder works, "" for libx265
// on the CPU. Device is the VA-API render node.
type OptimizeEncoder struct {
	Mode   string
	Device string
}

// OptimizeEncoder is the encoder for a re-encode now: the resolved GPU when
// its HEVC encoder passed the test encode, else the CPU. NVENC and
// VideoToolbox are left out on purpose: the arguments of those two were
// never tried against a remux-sized source; the encoders in use are QSV
// and VAAPI on Intel GPUs, and the CPU.
func (a *Accel) OptimizeEncoder() OptimizeEncoder {
	_, st := a.State()
	if !st.HEVC {
		return OptimizeEncoder{}
	}
	switch st.Mode {
	case HWQSV:
		return OptimizeEncoder{Mode: HWQSV}
	case HWVAAPI:
		return OptimizeEncoder{Mode: HWVAAPI, Device: st.Device}
	}
	return OptimizeEncoder{}
}

// OptimizeVideo describes one video re-encode: Index is the ffprobe index of
// the main video stream (a cover picture may come before it), Src what it
// is now, OutHeight and Bitrate (bit/s) what it becomes, MovTextSubs the
// indices of the mov_text subtitles, which Matroska cannot hold as they are.
// DataStreams are the indices of the file's data streams, which the command
// leaves out: every stream after one has an output index lower by one.
type OptimizeVideo struct {
	Index, OutHeight int
	Bitrate          int64
	Src              VideoStream
	MovTextSubs      []int
	DataStreams      []int
}

// outIndex is the output index of the input stream i: ffmpeg numbers the
// streams it writes, and the data streams (-map -0:d) are not among them.
func (v OptimizeVideo) outIndex(i int) int {
	n := i
	for _, d := range v.DataStreams {
		if d < i {
			n--
		}
	}
	return n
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

// OptimizeVideoArgs assembles the ffmpeg command line (without the binary
// name) that copies in to out, a Matroska file, with the main video stream
// re-encoded to HEVC. Everything else is copied as it is, in the same order,
// so the stream indices that other tables key on stay valid. The progress
// goes to stdout.
func OptimizeVideoArgs(in, out string, v OptimizeVideo, enc OptimizeEncoder) ([]string, error) {
	opts, operand, err := InputArgs(in)
	if err != nil {
		return nil, err
	}
	if v.Bitrate <= 0 {
		return nil, fmt.Errorf("optimize: bitrate %d", v.Bitrate)
	}
	src := v.Src
	deep := src.tenBit()
	h := v.OutHeight &^ 1 // encoders need even dimensions; 0 keeps the size
	maxrate := v.Bitrate * 3 / 2
	// Every option names the encoded stream by its output index: the cover
	// picture is a video stream too, and ffmpeg refuses a filter on a stream
	// that is copied.
	idx := ":" + strconv.Itoa(v.outIndex(v.Index))
	rate := []string{"-b" + idx, strconv.FormatInt(v.Bitrate, 10), "-maxrate" + idx, strconv.FormatInt(maxrate, 10),
		"-bufsize" + idx, strconv.FormatInt(2*maxrate, 10)}
	codec := "-c" + idx

	a := optimizeBase()
	var vf string
	var venc []string
	switch enc.Mode {
	case HWQSV:
		// the CPU's frames are p010le, the GPU's p010: same layout
		pix := "nv12"
		if deep {
			pix = "p010le"
		}
		vf = scaleFilter(h, pix)
		if qsvDecodable(src.Codec, src.PixFmt) {
			// the frames stay on the iGPU: VA-API scales them there, or
			// with no resize to do there is no filter at all (qsvFrames)
			if qsvResizes(h, src.Height) {
				a = append(a, qsvVAAPIDevices()...)
			}
			a = append(a, "-hwaccel", "qsv", "-hwaccel_output_format", "qsv")
			vf = qsvFrames(h, src.Height, deep, pix)
		}
		venc = []string{codec, "hevc_qsv"}
		// Alder Lake + iHD only opens the encoder in low-power (VDEnc)
		// mode with bitrate rate control; ICQ (-global_quality) fails.
		if encLowPower("hevc_qsv") {
			venc = append(venc, "-low_power", "1")
		}
		venc = append(venc, "-preset", "medium")
		venc = append(venc, rate...)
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
			a = append(a, "-hwaccel", "vaapi", "-hwaccel_device", dev, "-hwaccel_output_format", "vaapi")
			vf = "scale_vaapi=format=" + pix
			if h > 0 {
				vf = "scale_vaapi=w=-2:h=" + strconv.Itoa(h) + ":format=" + pix
			}
		} else {
			a = append(a, "-init_hw_device", "vaapi=va:"+dev, "-filter_hw_device", "va")
			vf = scaleFilter(h, swPix) + ",hwupload"
		}
		venc = []string{codec, "hevc_vaapi"}
		if encLowPower("hevc_vaapi") {
			venc = append(venc, "-low_power", "1")
		}
		venc = append(venc, "-rc_mode", "VBR")
		venc = append(venc, rate...)
	default:
		pix := "yuv420p"
		if deep {
			pix = "yuv420p10le"
		}
		vf = scaleFilter(h, pix)
		venc = append([]string{codec, "libx265", "-preset", "medium"}, rate...)
	}
	a = append(a, opts...)
	a = append(a, "-i", operand, "-map", "0", "-map", "-0:d", "-c", "copy")
	a = append(a, venc...)
	if vf != "" {
		a = append(a, "-filter"+idx, vf)
	}
	// Passthrough keeps every frame at its own time, and the encoder's time
	// base must be fine enough to hold it (encTimeBase): by every encoder,
	// the CPU's included (a 29.97 segment among 23.976 ones shares ticks of
	// 1/frame_rate in libx265's output too).
	a = append(a, "-fps_mode"+idx, "passthrough")
	a = append(a, encTimeBaseArgs(strconv.Itoa(v.outIndex(v.Index)))...)
	if deep {
		a = append(a, "-profile"+idx, "main10")
	}
	if src.HDR {
		// the encoder must not guess the picture's colour: HDR is
		// BT.2020 with the source's transfer
		a = append(a, "-color_primaries"+idx, "bt2020", "-color_trc"+idx, src.HDRTransfer(), "-colorspace"+idx, "bt2020nc")
	}
	for _, i := range v.MovTextSubs {
		a = append(a, "-c:"+strconv.Itoa(v.outIndex(i)), "srt")
	}
	return append(a, "-map_metadata", "0", "-map_chapters", "0", "-max_muxing_queue_size", "4096",
		"-f", "matroska", "-progress", "pipe:1", "-nostats", out), nil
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
