package api

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/progress"
)

var (
	countedReads  atomic.Int64
	registerReads sync.Once
	onRead        func(q string) // hears each counted read before it runs
)

type readCounter struct{ driver.Driver }

func (d readCounter) Open(name string) (driver.Conn, error) {
	c, err := d.Driver.Open(name)
	return countedConn{c}, err
}

// countedConn counts the reads; it has what the library repo's reads need.
type countedConn struct{ driver.Conn }

func (c countedConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	countedReads.Add(1)
	if onRead != nil {
		onRead(q)
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

// newCountedLibEnv is newLibEnv with the library's and the progress store's
// reads counted (countedReads). Not for parallel tests.
func newCountedLibEnv(t *testing.T) *libEnv {
	registerReads.Do(func() {
		reg, _ := sql.Open("sqlite", "") // the registered driver: it has the database's SQL functions
		sql.Register("sqlite-reads", readCounter{reg.Driver()})
		reg.Close()
	})
	return newLibEnvWith(t, func(d *Deps, base *sql.DB) {
		var seq int
		var name, file string
		if err := base.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file); err != nil {
			t.Fatal(err)
		}
		counted, err := db.OpenDriver("sqlite-reads", file)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { counted.Close() })
		d.Library, d.Progress = library.NewRepo(counted), progress.New(counted)
	})
}

// readsOf is what a GET costs the library and the progress store.
func (e *libEnv) readsOf(url string) int64 {
	e.t.Helper()
	countedReads.Store(0)
	if w := e.do("GET", url, "", e.admin); w.Code != 200 {
		e.t.Fatalf("%s: %d %s", url, w.Code, w.Body)
	}
	return countedReads.Load()
}

// A page of comics, a comic's page and the books page cost the same reads
// however many volumes, comics or films to watch there are.
func TestBookPagesReadsDoNotGrow(t *testing.T) {
	e := newCountedLibEnv(t)
	ctx := context.Background()
	small, _ := e.comic("Берсерк", "16+", 2)
	films := 0
	want := func(n int) {
		for range n {
			films++
			id, _ := e.movie("Фильм "+itoa(int64(films)), "16+", "x")
			if err := e.prog.AddToWatchlist(ctx, 1, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	want(2)
	e.readsOf("/api/books/home") // what is asked once in a process
	comics, page, home := e.readsOf("/api/books?kind=comic"), e.readsOf("/api/books/"+itoa(small)), e.readsOf("/api/books/home")
	big, _ := e.comic("Ван-Пис", "16+", 12)
	for i := range 6 {
		e.comic("Манга "+itoa(int64(i)), "16+", 1)
	}
	want(120)
	if got := e.readsOf("/api/books?kind=comic"); got != comics {
		t.Errorf("a page of comics: %d reads for 1, %d for 8", comics, got)
	}
	if got := e.readsOf("/api/books/" + itoa(big)); got != page {
		t.Errorf("a comic's page: %d reads for 2 volumes, %d for 12", page, got)
	}
	if got := e.readsOf("/api/books/home"); got != home {
		t.Errorf("the books page: %d reads for 2 films to watch, %d for 122", home, got)
	}
}

// A song another device adds while the profile's edit is worked out is
// kept, and the edit still applies.
func TestPlaylistEditMeetsAnother(t *testing.T) {
	e := newCountedLibEnv(t)
	_, a := e.simpleAlbum("Кино", "Ночь", 3)
	_, b := e.simpleAlbum("Кино", "46", 1)
	w := e.do("POST", "/api/music/playlists", `{"name":"Дорога","trackIds":[`+itoa(a[0])+`,`+itoa(a[1])+`]}`, e.admin)
	id := decodeJSON[PlaylistDTO](t, w.Body.Bytes()).ID
	added := false
	onRead = func(q string) {
		if !added && strings.Contains(q, "JOIN tracks") {
			added = true
			e.mustExec(`INSERT INTO playlist_items(playlist_id,item_id,idx) VALUES(?,?,2)`, id, b[0])
		}
	}
	defer func() { onRead = nil }()
	w = e.do("PATCH", "/api/music/playlists/"+itoa(id), `{"remove":[0]}`, e.admin)
	if w.Code != 200 || !added {
		t.Fatalf("%d %s (added %v)", w.Code, w.Body, added)
	}
	out := decodeJSON[playlistOut](t, e.do("GET", "/api/music/playlists/"+itoa(id), "", e.admin).Body.Bytes())
	if len(out.Tracks) != 2 || out.Tracks[0].ID != a[1] || out.Tracks[1].ID != b[0] {
		t.Fatalf("the list: %+v", out.Tracks)
	}
}

// Editing a playlist asks nothing of the database outside its transaction:
// it works with one connection.
func TestPlaylistEditTakesOneConnection(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	_, tr := e.simpleAlbum("Кино", "Ночь", 3)
	w := e.do("POST", "/api/music/playlists", `{"name":"Дорога","trackIds":[`+itoa(tr[0])+`,`+itoa(tr[1])+`,`+itoa(tr[2])+`]}`, e.admin)
	id := decodeJSON[PlaylistDTO](t, w.Body.Bytes()).ID
	e.db.SetMaxOpenConns(1)
	done := make(chan int, 1)
	go func() {
		done <- e.do("PATCH", "/api/music/playlists/"+itoa(id), `{"order":[2,0,1]}`, e.admin).Code
	}()
	select {
	case code := <-done:
		if code != 200 {
			t.Fatalf("reorder: %d", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the edit waits for a second connection")
	}
}

// A playlist costs the library the same reads whatever its length.
func TestPlaylistReadsDoNotGrowWithTheList(t *testing.T) {
	e := newCountedLibEnv(t)
	var ids []string
	for _, al := range []string{"Группа крови", "Ночь", "46", "Звезда", "Кино", "Чёрный альбом"} {
		_, tr := e.simpleAlbum("Кино", al, 1)
		ids = append(ids, itoa(tr[0]))
	}
	reads := func(tracks []string) int64 {
		w := e.do("POST", "/api/music/playlists", `{"name":"Дорога","trackIds":[`+strings.Join(tracks, ",")+`]}`, e.admin)
		url := "/api/music/playlists/" + itoa(decodeJSON[PlaylistDTO](t, w.Body.Bytes()).ID)
		countedReads.Store(0)
		w = e.do("GET", url, "", e.admin)
		if out := decodeJSON[playlistOut](t, w.Body.Bytes()); len(out.Tracks) != len(tracks) {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return countedReads.Load()
	}
	// the same song twice is listed twice
	two, many := reads(ids[:2]), reads(append(ids, ids[0]))
	if two != many {
		t.Fatalf("%d reads for 2 songs, %d for %d", two, many, len(ids)+1)
	}
}
