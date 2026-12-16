package jellyfin

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/antresol-app/antresol/internal/media"
)

// capsPlayer is a Player whose only used method is Caps (the caps as given).
type capsPlayer struct{ Player }

func (capsPlayer) Caps(_ *http.Request, c media.ClientCaps) media.ClientCaps { return c }

func dvP5Probe() media.ProbeResult {
	return media.ProbeResult{Container: "mp4", Video: &media.VideoStream{Codec: "hevc", CodecTag: "dvhe", Height: 2160, BitDepth: 10,
		DolbyVision: true, DVProfile: 5}, Audio: []media.AudioStream{{Index: 1, Codec: "aac", Default: true}}}
}

// A Jellyfin client's HLS copy of a profile 5 picture stays dvh1 with its
// record; a re-encode of it is refused (no compatible stream), not tinted.
func TestDecideDolbyVisionP5(t *testing.T) {
	s := &Server{Player: capsPlayer{}}
	r := httptest.NewRequest("POST", "/Items/1/PlaybackInfo", nil)
	hevc := &DeviceProfile{TranscodingProfiles: []TranscodingProfile{{Type: "Video", Protocol: "hls", VideoCodec: "hevc,h264", AudioCodec: "aac"}}}
	dec, err := s.decide(r, dvP5Probe(), PlaybackInfoDto{DeviceProfile: hevc}, nil, 0, true)
	if err != nil || dec.direct || dec.d.Mode != "remux" || !dec.d.KeepDV || !dec.d.FMP4 {
		t.Fatalf("%+v %v", dec, err)
	}
	h264 := &DeviceProfile{TranscodingProfiles: []TranscodingProfile{{Type: "Video", Protocol: "hls", VideoCodec: "h264", AudioCodec: "aac"}}}
	if _, err := s.decide(r, dvP5Probe(), PlaybackInfoDto{DeviceProfile: h264}, nil, 0, true); !errors.Is(err, errNoStream) {
		t.Fatalf("h264 only: %v", err)
	}
}
