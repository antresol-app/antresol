package subsonic

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/library"
)

// readHook is the SQLite driver with hear called before each read.
type readHook struct {
	driver.Driver
	hear func(q string)
}

func (d readHook) Open(name string) (driver.Conn, error) {
	c, err := d.Driver.Open(name)
	return hookedConn{c, d.hear}, err
}

type hookedConn struct {
	driver.Conn
	hear func(q string)
}

func (c hookedConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.hear(q)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

// playlistOf makes a playlist of these songs and returns its id.
func (e *env) playlistOf(ids ...int64) string {
	args := []string{"name", "Дорога"}
	for _, id := range ids {
		args = append(args, "songId", itoa(id))
	}
	return e.mustOK(e.call("createPlaylist", args...))["playlist"].(map[string]any)["id"].(string)
}

// Editing a playlist asks nothing of the database outside its transaction:
// it works with one connection.
func TestPlaylistEditTakesOneConnection(t *testing.T) {
	for _, c := range []struct {
		method, param string
	}{{"updatePlaylist", "songIdToAdd"}, {"createPlaylist", "songId"}} {
		t.Run(c.method, func(t *testing.T) {
			e := newEnv(t)
			_, tr := e.album("Кино", "Ночь", 1986, "", tTrack{1, "Раз"}, tTrack{2, "Два"}, tTrack{3, "Три"})
			id := e.playlistOf(tr[0], tr[1])
			e.db.SetMaxOpenConns(1)
			done := make(chan map[string]any, 1)
			go func() { done <- e.call(c.method, "playlistId", id, c.param, itoa(tr[2])) }()
			select {
			case out := <-done:
				e.mustOK(out)
			case <-time.After(20 * time.Second):
				t.Fatal("the edit waits for a second connection")
			}
		})
	}
}

// A song another device adds while the edit is worked out is kept, and the
// edit still applies.
func TestPlaylistEditMeetsAnother(t *testing.T) {
	e := newEnv(t)
	_, tr := e.album("Кино", "Ночь", 1986, "", tTrack{1, "Раз"}, tTrack{2, "Два"}, tTrack{3, "Три"})
	id := e.playlistOf(tr[0], tr[1])
	added := false
	sql.Register("sqlite-hook", readHook{e.db.Driver(), func(q string) {
		if !added && strings.Contains(q, "JOIN tracks") {
			added = true
			if _, err := e.db.Exec(`INSERT INTO playlist_items(playlist_id,item_id,idx) VALUES(?,?,2)`, strings.TrimPrefix(id, "pl-"), tr[2]); err != nil {
				t.Error(err)
			}
		}
	}})
	var seq int
	var name, file string
	if err := e.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	hooked, err := db.OpenDriver("sqlite-hook", file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hooked.Close() })
	e.srv.Library = library.NewRepo(hooked)
	e.mustOK(e.call("updatePlaylist", "playlistId", id, "songIndexToRemove", "0"))
	if !added {
		t.Fatal("the other device's song was not added")
	}
	pl := e.mustOK(e.call("getPlaylist", "id", id))["playlist"].(map[string]any)
	if got := entryIDs(pl); len(got) != 2 || got[0] != itoa(tr[1]) || got[1] != itoa(tr[2]) {
		t.Fatalf("the list: %v", got)
	}
}
