package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/extaudio"
	"github.com/antresol-app/antresol/internal/media"
)

// multiProbe: a 2 h 1080p movie with an English AC-3 (the default) and a
// Russian DTS track.
const multiProbe = `{"Container":"mkv","DurationMs":7200000,"Video":{"Codec":"h264","Width":1920,"Height":1080,"BitDepth":8,"BitRate":10000000},
 "Audio":[{"Index":1,"Codec":"ac3","Lang":"eng","Title":"Original","Channels":6,"Default":true,"BitRate":640000},
  {"Index":2,"Codec":"dts","Lang":"rus","Channels":6,"BitRate":1536000}]}`

// newMultiAudioEnv: multiProbe's movie with «Фильм.Студия А.mka» (AC-3
// 5.1, an external voice-over) beside it; its src.
func newMultiAudioEnv(t *testing.T) (*copyEnv, int64, int64, string) {
	c := newCopyEnv(t, func(d *Deps, _ *sql.DB) {
		d.Probe = func(_ context.Context, p string) (media.ProbeResult, error) {
			return media.ProbeResult{DurationMs: 7_200_000, Audio: []media.AudioStream{{Codec: "ac3", Channels: 6, BitRate: 448_000}}}, nil
		}
	})
	it, f := c.movie("Фильм", "16+", "0123456789")
	c.probeJSON(f, multiProbe)
	c.writeNextTo(f, "Фильм.Студия А.mka", []byte("a"))
	return c, it, f, extaudio.ID(filepath.Join(c.media, "Фильм.Студия А.mka"))
}

func (c *copyEnv) postBody(body string) (int, media.CopyStatus, string) {
	w := c.do("POST", "/api/device-copies", body, c.admin)
	var st media.CopyStatus
	json.Unmarshal(w.Body.Bytes(), &st)
	return w.Code, st, w.Body.String()
}

// A copy of several tracks maps each, in the order asked, tagged and the
// first the default; the ordered set is the copy's id. One track asked as
// a list is the copy the old single audioIndex/audioSrc names.
func TestDeviceCopyMultiAudio(t *testing.T) {
	t.Parallel()
	c, _, f, src := newMultiAudioEnv(t)
	fid := itoa(f)
	code, multi, body := c.postBody(`{"fileId":` + fid + `,"quality":"original","audio":[{"src":"` + src + `"},{"index":1},{"index":2}]}`)
	if code != 202 {
		t.Fatalf("%d %s", code, body)
	}
	c.waitReady(multi.ID, c.admin)
	j := strings.Join(c.lastArgs(), " ")
	for _, s := range []string{
		"-format_whitelist " + media.AudioFormats + " -i file:" + filepath.Join(c.media, "Фильм.Студия А.mka"),
		"-map 0:v:0 -map 1:a:0 -map 0:1 -map 0:2",
		"-c:a:0 copy -metadata:s:a:0 language=rus -metadata:s:a:0 title=Студия А -disposition:a:0 default",
		"-c:a:1 copy -metadata:s:a:1 language=eng -metadata:s:a:1 title=Original -disposition:a:1 0",
		"-c:a:2 aac -b:a:2 192k -ac:a:2 2 -metadata:s:a:2 language=rus -disposition:a:2 0",
	} {
		if !strings.Contains(j, s) {
			t.Errorf("missing %q in %s", s, j)
		}
	}
	// the same set again: the same copy; another order: another copy
	if code, st, body := c.postBody(`{"fileId":` + fid + `,"quality":"original","audio":[{"index":2000,"src":"` + src + `"},{"index":1},{"index":2},{"index":1}]}`); code != 200 || st.ID != multi.ID {
		t.Fatalf("again: %d %s (want %s)", code, body, multi.ID)
	}
	_, other, _ := c.postBody(`{"fileId":` + fid + `,"quality":"original","audio":[{"src":"` + src + `"},{"index":2},{"index":1}]}`)
	if other.ID == multi.ID || other.ID == "" {
		t.Fatal(other.ID, multi.ID)
	}
	c.waitReady(other.ID, c.admin)

	// back-compat: one track as a list is the old request's copy
	_, old, _ := c.postBody(`{"fileId":` + fid + `,"quality":"original","audioIndex":2}`)
	c.waitReady(old.ID, c.admin)
	oldArgs := strings.Join(c.lastArgs(), " ")
	if strings.Contains(oldArgs, "-disposition") || strings.Contains(oldArgs, "-c:a:0") {
		t.Fatalf("single track: %s", oldArgs)
	}
	if code, st, body := c.postBody(`{"fileId":` + fid + `,"quality":"original","audio":[{"index":2}]}`); code != 200 || st.ID != old.ID {
		t.Fatalf("list of one: %d %s (want %s)", code, body, old.ID)
	}
	_, oldExt, _ := c.postBody(`{"fileId":` + fid + `,"quality":"original","audioIndex":2000,"audioSrc":"` + src + `"}`)
	c.waitReady(oldExt.ID, c.admin)
	if code, st, body := c.postBody(`{"fileId":` + fid + `,"quality":"original","audio":[{"src":"` + src + `"}]}`); code != 200 || st.ID != oldExt.ID {
		t.Fatalf("external list of one: %d %s (want %s)", code, body, oldExt.ID)
	}
	// tracks that are gone are left out; none left: the server's choice
	if code, st, body := c.postBody(`{"fileId":` + fid + `,"quality":"original","audio":[{"src":"00000000"},{"index":9},{"index":2}]}`); code != 200 || st.ID != old.ID {
		t.Fatalf("gone ones: %d %s (want %s)", code, body, old.ID)
	}
	_, none, _ := c.postBody(`{"fileId":` + fid + `,"quality":"original"}`)
	c.waitReady(none.ID, c.admin)
	if code, st, body := c.postBody(`{"fileId":` + fid + `,"quality":"original","audio":[{"src":"00000000"}]}`); code != 200 || st.ID != none.ID {
		t.Fatalf("all gone: %d %s (want %s)", code, body, none.ID)
	}
	// a list none of which is left: the server's choice, the old fields unread
	if code, st, body := c.postBody(`{"fileId":` + fid + `,"quality":"original","audioIndex":2,"audio":[{"index":9}]}`); code != 200 || st.ID != none.ID {
		t.Fatalf("all gone with audioIndex: %d %s (want %s)", code, body, none.ID)
	}
	// a list wins over the old fields
	if code, st, body := c.postBody(`{"fileId":` + fid + `,"quality":"original","audioIndex":1,"audio":[{"index":2}]}`); code != 200 || st.ID != old.ID {
		t.Fatalf("list and audioIndex: %d %s", code, body)
	}
}

func TestDeviceCopyOptions(t *testing.T) {
	t.Parallel()
	c, it, f, src := newMultiAudioEnv(t)
	if _, err := c.db.Exec(`UPDATE items SET meta_json='{"orig_lang":"en"}' WHERE id=?`, it); err != nil {
		t.Fatal(err)
	}
	get := func(q string) (copyOptions, int, string) {
		w := c.do("GET", "/api/device-copies/options?fileId="+itoa(f)+q, "", c.admin)
		var out copyOptions
		json.Unmarshal(w.Body.Bytes(), &out)
		return out, w.Code, w.Body.String()
	}
	const hour2 = 7_200_000
	out, code, body := get("&quality=original")
	if code != 200 || out.FileID != f || out.DurationMs != hour2 || out.Quality.Applied != "original" ||
		out.Video != (copyVideoOption{Copy: true, Height: 1080, Bytes: 10_000_000 * hour2 / 8000}) {
		t.Fatalf("%d %s", code, body)
	}
	want := []copyAudioOption{
		{Index: 1, Codec: "ac3", Channels: 6, Lang: "eng", Title: "Original", Copy: true, Bytes: 640_000 * hour2 / 8000, Preferred: true, Original: true},
		{Index: 2, Codec: "dts", Channels: 6, Lang: "rus", Copy: false, Bytes: media.DeviceCopyAACBitRate * hour2 / 8000},
		{Index: 2000, Src: src, External: true, Codec: "ac3", Channels: 6, Lang: "rus", Title: "Студия А", Copy: true,
			Bytes: 448_000 * hour2 / 8000},
	}
	if len(out.Audio) != len(want) {
		t.Fatalf("%s", body)
	}
	for i := range want {
		if out.Audio[i] != want[i] {
			t.Errorf("track %d:\n got %+v\nwant %+v", i, out.Audio[i], want[i])
		}
	}
	for _, k := range []string{`"preferred":`, `"original":`, `"bytes":`, `"lang":"eng"`, `"video":{"copy":true,"height":1080,"bytes":`} {
		if !strings.Contains(body, k) {
			t.Errorf("no %s in %s", k, body)
		}
	}
	// a capped quality: the video re-encoded under its cap
	if out, code, body := get("&quality=720"); code != 200 || out.Video != (copyVideoOption{Height: 720, Bytes: 4_000_000 * hour2 / 8000}) {
		t.Fatalf("720: %d %s", code, body)
	}
	if _, code, _ := get("&quality=8k"); code != 400 {
		t.Fatalf("bad quality: %d", code)
	}
	if w := c.do("GET", "/api/device-copies/options?fileId=x", "", c.admin); w.Code != 400 {
		t.Fatalf("bad id: %d", w.Code)
	}
	// hidden from a kid as the copy is
	if w := c.do("GET", "/api/device-copies/options?fileId="+itoa(f), "", c.kid("12")); w.Code != 404 {
		t.Fatalf("kid: %d %s", w.Code, w.Body)
	}
}
