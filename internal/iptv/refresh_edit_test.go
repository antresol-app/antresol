package iptv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/channels"
)

// Reading the sources takes one connection of the pool: viewers asking at
// once would otherwise hold one each and wait for a second for ever.
func TestVisibleTakesOneConnection(t *testing.T) {
	t.Parallel()
	e := newSvcEnv(t)
	e.source("A", "/pl.m3u", nil)
	e.svc.Store.DB.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := e.svc.Visible(ctx, channels.Viewer{ID: 1}, 0); err != nil {
		t.Fatal(err)
	}
}

// during serves body at every address after calling edit, once: an edit
// made while the server downloads.
func during(t *testing.T, code int, body string, edit func()) (string, *[]string) {
	t.Helper()
	asked := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if *asked = append(*asked, r.URL.Path); len(*asked) == 1 {
			edit()
		}
		w.WriteHeader(code)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, asked
}

// What an admin changes in a source while its playlist is downloaded stays,
// whether the refresh succeeds or not; a new address is fetched in its turn.
func TestSourceEditedDuringRefresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, c := range []struct {
		name  string
		code  int
		moved bool
	}{{"stored", 200, false}, {"failed", 500, false}, {"new address", 200, true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newSvcEnv(t)
			src := e.source("A", "/unused", nil)
			var base string
			base, asked := during(t, c.code, m3u("Тест", 1, 5, "Новости"), func() {
				cur, err := e.svc.Store.Source(ctx, src.ID)
				if err != nil {
					t.Error(err)
				}
				cur.Name, cur.Profiles, cur.HideURLs, cur.RefreshHours = "Дом", []int64{7}, true, 6
				if c.moved {
					cur.URLEnc, _ = e.svc.Seal.Seal(base + "/new.m3u")
				}
				if _, err := e.svc.Store.SaveSource(ctx, cur); err != nil {
					t.Error(err)
				}
			})
			src.URLEnc, _ = e.svc.Seal.Seal(base + "/old.m3u")
			if _, err := e.svc.Store.SaveSource(ctx, src); err != nil {
				t.Fatal(err)
			}
			_, err := e.svc.RefreshSource(ctx, src.ID, false)
			if (err != nil) != (c.code != 200) {
				t.Fatal(err)
			}
			got, err := e.svc.Store.Source(ctx, src.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != "Дом" || !slices.Equal(got.Profiles, []int64{7}) || !got.HideURLs || got.RefreshHours != 6 {
				t.Errorf("the edit was undone: %+v", got)
			}
			if ok := c.code == 200; got.LastTry.IsZero() || got.LastOK.IsZero() == ok || (got.LastErr == "") != ok || (got.DefaultShown != nil) != ok {
				t.Errorf("the refresh's own columns: %+v", got)
			}
			want := []string{"/old.m3u"}
			if c.moved {
				want = append(want, "/new.m3u")
			}
			if u, _ := e.svc.PlaylistURL(ctx, got); !slices.Equal(*asked, want) || u != base+want[len(want)-1] {
				t.Errorf("asked %v, address now %s", *asked, u)
			}
		})
	}
}

// The same for a guide.
func TestGuideEditedDuringRefresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, c := range []struct {
		name  string
		code  int
		moved bool
	}{{"stored", 200, false}, {"failed", 500, false}, {"new address", 200, true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newSvcEnv(t)
			src := e.source("A", "/unused", nil)
			g := EPGURL{SourceID: src.ID, RefreshHours: 24}
			var base string
			base, asked := during(t, c.code, `<tv><channel id="a"><display-name>A</display-name></channel></tv>`, func() {
				cur, err := e.svc.Store.EPGURL(ctx, g.ID)
				if err != nil {
					t.Error(err)
				}
				cur.RefreshHours, cur.Position, cur.RefreshOnOpen = 6, 3, true
				if c.moved {
					cur.URLEnc, _ = e.svc.Seal.Seal(base + "/new.xml")
				}
				if _, err := e.svc.Store.SaveEPGURL(ctx, cur); err != nil {
					t.Error(err)
				}
			})
			g.URLEnc, _ = e.svc.Seal.Seal(base + "/old.xml")
			g, err := e.svc.Store.SaveEPGURL(ctx, g)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.svc.RefreshEPG(ctx, g.ID); (err != nil) != (c.code != 200) {
				t.Fatal(err)
			}
			got, err := e.svc.Store.EPGURL(ctx, g.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.RefreshHours != 6 || got.Position != 3 || !got.RefreshOnOpen {
				t.Errorf("the edit was undone: %+v", got)
			}
			if ok := c.code == 200; got.LastTry.IsZero() || got.LastOK.IsZero() == ok || (got.LastErr == "") != ok {
				t.Errorf("the refresh's own columns: %+v", got)
			}
			want := []string{"/old.xml"}
			if c.moved {
				want = append(want, "/new.xml")
			}
			if u, _ := e.svc.Seal.Open(got.URLEnc); !slices.Equal(*asked, want) || u != base+want[len(want)-1] {
				t.Errorf("asked %v, address now %s", *asked, u)
			}
		})
	}
}
