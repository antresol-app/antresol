package library

import (
	"context"
	"fmt"
	"reflect"
	"testing"
)

// The songs' total is the visible ones, as they are added, go missing, come
// back and are deleted.
func TestSongCount(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	ctx := context.Background()
	check := func(when string, want int) {
		t.Helper()
		tracks, total, err := r.Songs(ctx, 2, 0)
		if err != nil || total != want || len(tracks) != min(want, 2) {
			t.Fatalf("%s: %d songs, total %d, want %d (%v)", when, len(tracks), total, want, err)
		}
		if n, err := r.SongCount(ctx); err != nil || n != want {
			t.Fatalf("%s: SongCount %d %v, want %d", when, n, err, want)
		}
	}
	check("empty", 0)
	album := kinoAlbum(t, r)
	check("an album", 3)
	tracks, err := r.AlbumTracks(ctx, album)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		when, q string
		want    int
	}{
		{"one missing", `UPDATE items SET missing_since='2026-01-01T00:00:00Z' WHERE id=?`, 2},
		{"back", `UPDATE items SET missing_since=NULL WHERE id=?`, 3},
		{"missing again", `UPDATE items SET missing_since='2026-01-01T00:00:00Z' WHERE id=?`, 2},
		{"deleted", `DELETE FROM items WHERE id=?`, 2},
	} {
		if _, err := r.db.Exec(step.q, tracks[1].ID); err != nil {
			t.Fatal(err)
		}
		check(step.when, step.want)
	}
	if _, err := r.db.Exec(`DELETE FROM items WHERE id=?`, tracks[0].ID); err != nil {
		t.Fatal(err)
	}
	check("a visible one deleted", 1)
}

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

// NoTotal leaves the page as it is.
func TestAlbumsNoTotal(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	ctx := context.Background()
	album := kinoAlbum(t, r)
	if _, err := r.db.Exec(`INSERT INTO users(id,name,avatar) VALUES(100,'a','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`INSERT INTO plays(user_id,item_id,played_at) SELECT 100,id,'2026-01-01T00:00:00Z' FROM items WHERE parent_id=?`, album); err != nil {
		t.Fatal(err)
	}
	if _, err := r.UpsertAlbumTracks(ctx, "Кино", []TrackInput{{File: FileInput{Path: "/m/Кино/Ночь/01.flac", Size: 1, Mtime: 1},
		AlbumDir: "/m/Кино/Ночь", Album: "Ночь", Title: "Ночь", Track: 1}}); err != nil {
		t.Fatal(err)
	}
	for sort, n := range map[string]int{"added": 2, "title": 2, "recent": 1} {
		q := AlbumQuery{Sort: sort, UserID: 100, Limit: 1}
		want, total, err := r.Albums(ctx, q)
		if err != nil || total != n || len(want) != 1 {
			t.Fatalf("%s: total %d %v", sort, total, err)
		}
		q.NoTotal = true
		got, total, err := r.Albums(ctx, q)
		if err != nil || total != 0 || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s without the total: %+v %d %v, want %+v", sort, got, total, err, want)
		}
	}
}

// 24000 tracks in 2000 albums, one in fifty missing; a profile that played
// 15000 times.
func BenchmarkMusicLists(b *testing.B) {
	r := newRepo(b)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO users(id,name,avatar) VALUES(100,'a','')`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<2000)
		 INSERT INTO items(id,kind,title,sort_title) SELECT i,'album','a'||i,'a'||i FROM n`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<24000)
		 INSERT INTO items(id,kind,parent_id,title,sort_title,missing_since) SELECT 10000+i,'track',1+i%2000,'t'||i,'t'||i,
		   CASE WHEN i%50=0 THEN '2026-01-01T00:00:00Z' END FROM n`,
		`INSERT INTO files(id,item_id,path,size,mtime) SELECT id,id,'/m/'||id,1,1 FROM items WHERE kind='track'`,
		`INSERT INTO tracks(item_id,file_id) SELECT id,id FROM items WHERE kind='track'`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<15000)
		 INSERT INTO plays(user_id,item_id,played_at) SELECT 100,10001+i*7%24000,'2026-01-01T00:00:00Z' FROM n`,
	} {
		if _, err := r.db.Exec(q); err != nil {
			b.Fatal(err)
		}
	}
	for _, c := range []struct {
		name string
		run  func() error
	}{
		{"count/joined", func() error {
			var n int
			return r.db.QueryRow(`SELECT COUNT(*) FROM items i JOIN tracks t ON t.item_id=i.id WHERE i.kind='track' AND i.missing_since IS NULL`).Scan(&n)
		}},
		{"count/SongCount", func() error { _, err := r.SongCount(ctx); return err }},
		{"recent/total", func() error {
			_, _, err := r.Albums(ctx, AlbumQuery{Sort: "recent", UserID: 100, Limit: 20})
			return err
		}},
		{"recent/NoTotal", func() error {
			_, _, err := r.Albums(ctx, AlbumQuery{Sort: "recent", UserID: 100, Limit: 20, NoTotal: true})
			return err
		}},
	} {
		b.Run(c.name, func(b *testing.B) {
			for range b.N {
				if err := c.run(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
