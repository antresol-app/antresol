package progress

import (
	"context"
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/antresol-app/antresol/internal/db/dbtest"
)

// continueWatchingAll is ContinueWatching said plainly: every row of the
// user is read and the list picked from them.
func continueWatchingAll(ctx context.Context, s *Store, userID int64, limit int, ownOnly bool) ([]Entry, error) {
	all, err := s.list(ctx, selectEntry+`WHERE p.user_id=? AND i.kind IN ('movie','episode') AND i.missing_since IS NULL`+ownOnlyCond(ownOnly)+`
	  ORDER BY p.updated_at DESC, p.rowid DESC`, userID)
	if err != nil {
		return nil, err
	}
	byItem := map[int64]Entry{}
	for _, e := range all {
		byItem[e.ItemID] = e
	}
	var out []Entry
	seen := map[int64]bool{}
	for _, e := range all {
		if e.SeriesID != 0 && seen[e.SeriesID] {
			continue
		}
		seen[e.SeriesID] = true
		if !e.Finished {
			out = append(out, e)
			continue
		}
		if e.SeriesID == 0 {
			continue
		}
		next, ok, err := s.nextEpisode(ctx, userID, e.SeriesID, ownOnly)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		n, had := byItem[next]
		if !had {
			n = Entry{UserID: userID, ItemID: next}
		}
		n.SeriesID, n.UpdatedAt = e.SeriesID, e.UpdatedAt
		out = append(out, n)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Whatever the history (ties in time, missing files, specials, a Family's
// rows), the list is the one picked from all the rows.
func TestContinueWatchingSameAsFromAllRows(t *testing.T) {
	e := newFamilyEnv(t)
	rnd := rand.New(rand.NewSource(1))
	var items []int64
	for i := range 12 {
		items = append(items, e.movie(fmt.Sprintf("Film %d", i)))
	}
	for i := range 8 {
		for n := range 5 {
			items = append(items, e.ep(fmt.Sprintf("Show %d", i), n/3, n%3+1)) // 1-3 are specials
		}
	}
	for round := range 60 {
		for range 6 {
			who := e.d
			if rnd.Intn(3) == 0 {
				who = e.f
			}
			at := e.at(round*10 + rnd.Intn(3))
			it := items[rnd.Intn(len(items))]
			switch rnd.Intn(4) {
			case 0, 1:
				e.must(e.s.SaveAt(ctx, who, it, int64(rnd.Intn(90)), 100, at))
			case 2:
				e.must(e.s.MarkWatchedAt(ctx, who, it, true, at))
			default:
				e.must(e.s.MarkWatchedAt(ctx, who, it, rnd.Intn(4) != 0, at))
			}
		}
		if _, err := e.s.db.Exec(`UPDATE items SET missing_since=CASE WHEN missing_since IS NULL THEN '2026-01-01T00:00:00Z' END WHERE id=?`,
			items[rnd.Intn(len(items))]); err != nil {
			t.Fatal(err)
		}
		for _, limit := range []int{0, 1, 3, 40} {
			for _, own := range []bool{false, true} {
				want, err := continueWatchingAll(ctx, e.s, e.d, limit, own)
				e.must(err)
				got, err := e.s.ContinueWatching(ctx, e.d, limit, own)
				e.must(err)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("round %d limit %d own %v:\n got %+v\nwant %+v", round, limit, own, got, want)
				}
			}
		}
	}
}

// A long history: 60 series of 100 episodes and 2000 movies, nearly all
// watched.
func BenchmarkContinueWatching(b *testing.B) {
	d, err := dbtest.Open(filepath.Join(b.TempDir(), "v.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer d.Close()
	for _, q := range []string{
		`INSERT INTO users(id,name,avatar) VALUES(100,'a','')`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<2000)
		 INSERT INTO items(id,kind,title) SELECT 10000+i,'movie','m'||i FROM n`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<60)
		 INSERT INTO items(id,kind,title) SELECT 1000+i,'series','s'||i FROM n`,
		`INSERT INTO items(id,kind,parent_id,title,season_no) SELECT id+1000,'season',id,'',1 FROM items WHERE kind='series'`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<100)
		 INSERT INTO items(kind,parent_id,title,season_no,episode_no) SELECT 'episode',s.id,'',1,i FROM items s, n WHERE s.kind='season'`,
		`INSERT INTO progress(user_id,item_id,position_ms,duration_ms,finished,updated_at)
		 SELECT 100,id,50,100,id%20<>0,strftime('%Y-%m-%dT%H:%M:%S.000000000Z',1700000000+id*7919%1000000,'unixepoch') FROM items WHERE kind IN ('movie','episode')`,
	} {
		if _, err := d.Exec(q); err != nil {
			b.Fatal(err)
		}
	}
	s := New(d)
	for name, list := range map[string]func() ([]Entry, error){
		"all-rows": func() ([]Entry, error) { return continueWatchingAll(ctx, s, 100, 20, false) },
		"picked":   func() ([]Entry, error) { return s.ContinueWatching(ctx, 100, 20, false) },
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				if got, err := list(); err != nil || len(got) != 20 {
					b.Fatal(len(got), err)
				}
			}
		})
	}
}
