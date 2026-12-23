package api

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/library"
)

var (
	countedReads  atomic.Int64
	registerReads sync.Once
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
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

// A playlist costs the library the same reads whatever its length.
func TestPlaylistReadsDoNotGrowWithTheList(t *testing.T) {
	registerReads.Do(func() {
		reg, _ := sql.Open("sqlite", "") // the registered driver: it has the database's SQL functions
		sql.Register("sqlite-reads", readCounter{reg.Driver()})
		reg.Close()
	})
	e := newLibEnvWith(t, func(d *Deps, base *sql.DB) {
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
		d.Library = library.NewRepo(counted)
	})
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
