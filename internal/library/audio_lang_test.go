package library

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/media"
)

// Every probe stored goes through SetProbe: a stated language is laid over
// it, over a re-probe after a rescan, and not over a file replaced by one
// with other tracks.
func TestSetProbeKeepsStatedLanguages(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	ctx := context.Background()
	in := MovieInput{Title: "Film", File: FileInput{Path: "/x/film.mkv", Size: 100, Mtime: 1}}
	if _, err := r.UpsertMovie(ctx, in); err != nil {
		t.Fatal(err)
	}
	f, err := r.FileByPath(ctx, in.File.Path)
	if err != nil {
		t.Fatal(err)
	}
	probe := media.ProbeResult{Video: &media.VideoStream{Codec: "h264"}, Audio: []media.AudioStream{
		{Index: 1, Codec: "ac3", Channels: 6}, {Index: 2, Codec: "ac3", Channels: 6}}}
	raw, _ := json.Marshal(probe)
	if _, err := r.db.ExecContext(ctx, `INSERT INTO audio_lang(file_id, stream_index, source, lang, layout, set_at) VALUES(?,1,'manual','rus',?,?)`,
		f.ID, audiolang.Layout(probe.Audio), time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	stored := func() []media.AudioStream {
		t.Helper()
		f, err := r.FileByPath(ctx, in.File.Path)
		if err != nil {
			t.Fatal(err)
		}
		var p media.ProbeResult
		if f.ProbeJSON != "" {
			if err := json.Unmarshal([]byte(f.ProbeJSON), &p); err != nil {
				t.Fatal(err)
			}
		}
		return p.Audio
	}
	if err := r.SetProbe(ctx, f.ID, string(raw), 1000); err != nil {
		t.Fatal(err)
	}
	if a := stored(); a[0].Lang != "rus" || !a[0].Stated || a[1].Lang != "" {
		t.Fatalf("first probe: %+v", a)
	}
	// a probe just made, for the caller that goes on with it
	p := probe
	p.Audio = append([]media.AudioStream(nil), probe.Audio...)
	if err := r.StatedLangs(ctx, f.ID, &p); err != nil || p.Audio[0].Lang != "rus" {
		t.Fatalf("%+v %v", p.Audio, err)
	}

	// a rescan of the changed file forgets the probe, not the statement
	in.File.Size, in.File.Mtime = 101, 2
	if _, err := r.UpsertMovie(ctx, in); err != nil {
		t.Fatal(err)
	}
	if a := stored(); a != nil {
		t.Fatalf("probe kept: %+v", a)
	}
	if err := r.SetProbe(ctx, f.ID, string(raw), 1000); err != nil {
		t.Fatal(err)
	}
	if a := stored(); a[0].Lang != "rus" {
		t.Fatalf("re-probe: %+v", a)
	}

	// another file under the same name, with another layout
	other := probe
	other.Audio = []media.AudioStream{{Index: 1, Codec: "aac", Channels: 2}, {Index: 2, Codec: "ac3", Channels: 6}}
	raw2, _ := json.Marshal(other)
	if err := r.SetProbe(ctx, f.ID, string(raw2), 1000); err != nil {
		t.Fatal(err)
	}
	if a := stored(); a[0].Lang != "" || a[0].Stated {
		t.Fatalf("another layout: %+v", a)
	}
}
