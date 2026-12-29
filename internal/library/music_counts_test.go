package library

import (
	"context"
	"fmt"
	"testing"
)

// AlbumFirstFiles is the file of AlbumTracks' first track, whatever the
// tracks' numbers and names.
func TestAlbumFirstFiles(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	ctx := context.Background()
	type tr struct {
		disc, no int
		title    string
	}
	var ids []int64
	for i, tracks := range [][]tr{
		{{1, 2, "Б"}, {1, 1, "В"}, {2, 1, "А"}},
		{{1, 0, "Track 10"}, {1, 0, "Track 9"}, {1, 0, "track 2"}}, // no numbers: by name
		{{0, 0, "Одна"}, {0, 0, "Одна"}},
		{{3, 7, "Последняя"}, {2, 9, "Б"}, {2, 9, "А"}},
	} {
		dir := fmt.Sprintf("/m/%d", i)
		var in []TrackInput
		for n, x := range tracks {
			in = append(in, TrackInput{File: FileInput{Path: fmt.Sprintf("%s/%d.flac", dir, n), Size: 1, Mtime: 1},
				AlbumDir: dir, Album: fmt.Sprint("Альбом ", i), Disc: x.disc, Track: x.no, Title: x.title})
		}
		id, err := r.UpsertAlbumTracks(ctx, "Кино", in)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	got, err := r.AlbumFirstFiles(ctx, append(ids, 999_999))
	if err != nil || len(got) != len(ids) {
		t.Fatalf("%d files of %d albums: %v", len(got), len(ids), err)
	}
	for _, id := range ids {
		tracks, err := r.AlbumTracks(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got[id].ID != tracks[0].FileID || got[id].ItemID == 0 {
			t.Errorf("album %d: file %d, want %d (%q)", id, got[id].ID, tracks[0].FileID, tracks[0].Title)
		}
	}
}
