package tracking

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/antresol-app/antresol/internal/db/dbtest"
	"github.com/antresol-app/antresol/internal/metadata/tmdb"
)

type textTMDB struct{}

func (textTMDB) TV(context.Context, int) (tmdb.Details, error) {
	return tmdb.Details{Seasons: []tmdb.SeasonCount{{Number: 1, Episodes: 1}}}, nil
}

func (textTMDB) Season(context.Context, int, int) (tmdb.SeasonDetails, error) {
	return tmdb.SeasonDetails{Episodes: []tmdb.Episode{{Number: 1, Name: "One", Overview: "About it", Runtime: 42}}}, nil
}

func (textTMDB) Movie(context.Context, int) (tmdb.Details, error) {
	return tmdb.Details{Overview: "A film", Runtime: 100, ReleaseDate: "2020-01-01"}, nil
}

// The refresh keeps each episode's overview and length with it.
func TestEpisodeTextStored(t *testing.T) {
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	st := &Store{DB: d}
	ctx := context.Background()
	for _, c := range []struct {
		kind, overview string
		runtime        int
	}{{"series", "About it", 42}, {"movie", "A film", 100}} {
		ti, err := st.EnsureTitle(ctx, c.kind, 7, "T", "")
		if err != nil {
			t.Fatal(err)
		}
		eps, _, err := NewTMDBSkeleton(textTMDB{}).Episodes(ctx, ti)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.ReplaceEpisodes(ctx, ti.ID, eps); err != nil {
			t.Fatal(err)
		}
		got, err := st.Episodes(ctx, ti.ID)
		if err != nil || len(got) != 1 || got[0].Overview != c.overview || got[0].Runtime != c.runtime {
			t.Fatalf("%s: %v %+v", c.kind, err, got)
		}
	}
}
