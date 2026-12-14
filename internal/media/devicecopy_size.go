package media

// DeviceCopyAACBitRate is the bit rate of an audio track a device copy
// re-encodes (AAC stereo, DeviceCopyArgs' -b:a).
const DeviceCopyAACBitRate = 192_000

// DeviceCopyAudioBytes estimates the bytes audio stream a takes in a copy
// durationMs long: re-encoded (copy false), AAC at DeviceCopyAACBitRate;
// copied, its own bit rate (or its Matroska statistics), else fileBytes
// when it is an external file holding only it (0: a stream of the video's
// file), else a usual rate of its codec and channels.
func DeviceCopyAudioBytes(a AudioStream, copy bool, durationMs, fileBytes int64) int64 {
	if durationMs <= 0 {
		return 0
	}
	if !copy {
		return DeviceCopyAACBitRate * durationMs / 8000
	}
	switch {
	case a.StatBytes > 0:
		return a.StatBytes
	case a.BitRate > 0:
		return a.BitRate * durationMs / 8000
	case a.StatBitRate > 0:
		return a.StatBitRate * durationMs / 8000
	case fileBytes > 0:
		return fileBytes
	}
	return usualAudioBitRate(a) * durationMs / 8000
}

// streamBitRate is a's probed bit rate, else its Matroska statistics' (0: unknown).
func streamBitRate(a AudioStream) int64 {
	if a.BitRate > 0 {
		return a.BitRate
	}
	return a.StatBitRate
}

// moreAudioBitRate is the bit rate further track t takes in a copy: AAC
// re-encoded, else its own, else its codec's usual 5.1 rate (an upper
// bound: the disk check must not run short).
func moreAudioBitRate(t DeviceCopyAudio) int64 {
	switch {
	case !t.Copy:
		return DeviceCopyAACBitRate
	case t.BitRate > 0:
		return t.BitRate
	}
	return usualAudioBitRate(AudioStream{Codec: t.Codec, Channels: 6})
}

// usualAudioBitRate is a common bit rate of a's codec and channels, for a
// stream whose own is unknown.
func usualAudioBitRate(a AudioStream) int64 {
	surround := a.Channels > 2
	switch normCodec(a.Codec) {
	case "ac3":
		if surround {
			return 448_000
		}
		return 192_000
	case "eac3":
		if surround {
			return 640_000
		}
		return 224_000
	case "aac", "mp3":
		if surround {
			return 384_000
		}
		return 160_000
	}
	if surround {
		return 1_500_000
	}
	return 320_000
}

// DeviceCopyVideoBytes estimates the bytes of the video of copy pl of a
// file of fileBytes probed as p: re-encoded under a bit rate cap, the cap
// over the duration (an upper bound: the encoder may stay under it);
// copied (or re-encoded without a cap), the source video's bit rate, else
// what the file's size leaves after its audio.
func DeviceCopyVideoBytes(p ProbeResult, pl DeviceCopyPlan, fileBytes int64) int64 {
	if p.DurationMs <= 0 || p.Video == nil {
		return 0
	}
	if !pl.VideoCopy && pl.MaxBitrate > 0 {
		return pl.MaxBitrate * p.DurationMs / 8000
	}
	if p.Video.BitRate > 0 {
		return p.Video.BitRate * p.DurationMs / 8000
	}
	rest := fileBytes
	for _, a := range p.Audio {
		rest -= DeviceCopyAudioBytes(a, true, p.DurationMs, 0)
	}
	return max(rest, 0)
}
