package api

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/media"
)

// dvP5Probe is a probe-cache row of a Dolby Vision profile 5 file (no
// compatible base layer).
const dvP5Probe = `{"Container":"mp4","DurationMs":5000,"Video":{"Codec":"hevc","CodecTag":"dvhe","Width":3840,"Height":2160,
 "BitDepth":10,"DolbyVision":true,"DVProfile":5},"Audio":[{"Index":1,"Codec":"aac","Default":true}]}`

// A client that says it shows no Dolby Vision gets the reason instead of a
// green and purple picture; one that shows profile 5 plays it.
func TestPlayRefusesDolbyVisionTheClientCannotShow(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	_, f := e.movie("Дом", "16+", "0123456789")
	e.probeJSON(f, dvP5Probe)
	caps := `"videoCodecs":["h264","hevc"],"audioCodecs":["aac"],"containers":["mp4"]`
	w := e.do("POST", "/api/play/"+itoa(f), `{"caps":{`+caps+`,"dvProfiles":[]}}`, e.admin)
	if w.Code != 415 || !strings.Contains(w.Body.String(), "Dolby Vision") || len(e.hls.started) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = e.do("POST", "/api/play/"+itoa(f), `{"caps":{`+caps+`,"dvProfiles":[5,8]}}`, e.admin)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"mode":"direct"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// An app older than dvProfiles is taken at its platform's word.
func TestWithAppDVProfiles(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind, platform string
		in, want       []int
	}{
		{auth.KindNative, auth.PlatformTVOS, nil, []int{5, 8}},
		{auth.KindNative, auth.PlatformIOS, nil, []int{5, 8}},
		{auth.KindNative, auth.PlatformAndroidTV, nil, []int{8}},
		{auth.KindNative, auth.PlatformAndroid, nil, []int{8}},
		{auth.KindNative, auth.PlatformAndroidTV, []int{5, 8}, []int{5, 8}}, // said: kept
		{auth.KindNative, auth.PlatformAndroidTV, []int{}, []int{}},
		{auth.KindNative, "", nil, nil},
		{auth.KindWeb, auth.PlatformWeb, nil, nil},
	} {
		r := httptest.NewRequest("POST", "/api/play/1", nil)
		r = r.WithContext(auth.WithSession(r.Context(), auth.Session{Kind: c.kind, Device: auth.DeviceInfo{Platform: c.platform}}))
		got := withAppDVProfiles(r, media.ClientCaps{DVProfiles: c.in}).DVProfiles
		if !slices.Equal(got, c.want) || (got == nil) != (c.want == nil) {
			t.Errorf("%s/%s %v: %v, want %v", c.kind, c.platform, c.in, got, c.want)
		}
	}
	// no session (the Jellyfin API): unknown
	if got := withAppDVProfiles(httptest.NewRequest("POST", "/", nil), media.ClientCaps{}).DVProfiles; got != nil {
		t.Fatalf("%v", got)
	}
}
