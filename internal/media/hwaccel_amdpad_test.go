package media

import (
	"context"
	"testing"
)

// AMD's HEVC encoder pads the picture to whole blocks and does not crop it in
// the stream's headers (a green band under a 1080p picture): such a transcode
// is H.264, one that needs no padding stays HEVC, and other GPUs keep HEVC.
func TestAMDPaddedHEVCIsH264(t *testing.T) {
	node := []string{"/dev/dri/renderD128"}
	accel := func(vendor string, works ...string) *Accel {
		f := fakeHW{goos: "linux", files: node, vendor: vendor, works: works}
		return fakeAccel(AccelConfig{Mode: "auto", HEVC: true}, ResolveHW(context.Background(), f.opts("auto")))
	}
	amd := accel("0x1002", "h264_vaapi", "hevc_vaapi")
	intel := accel("0x8086", "h264_vaapi", "hevc_vaapi")
	for _, c := range []struct {
		name         string
		a            *Accel
		w, h, target int
		hevc         bool
	}{
		{"4K to 1080: 1088 rows", amd, 3840, 2160, 1080, false},
		{"2:1 4K to 1080: 2176x1088", amd, 3840, 1920, 1080, false},
		{"1080 as it is", amd, 1920, 1080, 0, false},
		{"4K to 720 fits", amd, 3840, 2160, 720, true},
		{"854 columns do not fit", amd, 1920, 1080, 480, false},
		{"4K as it is fits", amd, 3840, 2160, 0, true},
		{"2:1 4K as it is fits", amd, 3840, 1920, 0, true},
		{"unknown size", amd, 0, 2160, 1080, false},
		{"intel's vaapi crops", intel, 3840, 2160, 1080, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if m := c.a.Mode(); m != HWVAAPI {
				t.Fatalf("mode %s", m)
			}
			d := c.a.plan(HWVAAPI, Decision{Mode: "transcode", VideoCodec: "hevc", SourcePixFmt: "yuv420p10le",
				SourceWidth: c.w, SourceHeight: c.h, TargetHeight: c.target, HEVCClient: true})
			if d.OutHEVC != c.hevc {
				t.Errorf("OutHEVC = %v, want %v", d.OutHEVC, c.hevc)
			}
		})
	}
}
