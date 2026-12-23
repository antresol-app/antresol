package api

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/antresol-app/antresol/internal/channels"
	"github.com/antresol-app/antresol/internal/screentime"
)

// A kid whose time ends while a channel plays: the player only reloads the
// media playlists from then on, and each of them refuses as the master does.
func TestChannelsScreenTimeEveryPlaylist(t *testing.T) {
	t.Parallel()
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) {
		svc := channels.New(db, nil)
		d.Channels, d.DB = svc, db
		d.ScreenTime = &screentime.Service{DB: db}
		svc.Live = &channels.Live{} // never reached: every ask is refused
	})
	m, _ := e.movie("Один", "6+", "a")
	e.withDuration()
	var c channelJSON
	w := e.do("POST", "/api/channels", `{"name":"Детский","rules":{"titles":[`+itoa(m)+`],"maxRating":"6+"}}`, e.admin)
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil || w.Code != 201 {
		t.Fatalf("create %d %s", w.Code, w.Body)
	}
	kid, kc := e.profile(`{"name":"Вася","isKid":true}`)
	e.limits(kid, `{"videoMin":0}`)
	for _, name := range []string{"index.m3u8", "video.m3u8", "audio-0.m3u8", "subs-0.m3u8"} {
		w := e.do("GET", "/api/channels/live/"+itoa(c.ID)+"/"+name, "", kc)
		if w.Code != 403 || w.Header().Get("X-Vault-Error") != "screen-time" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}
