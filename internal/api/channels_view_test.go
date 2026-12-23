package api

import (
	"strings"
	"testing"
)

// The external channels' view is kept between reads; a request that writes
// drops it, so an edit shows in the next answer.
func TestExternalViewDroppedByAWrite(t *testing.T) {
	t.Parallel()
	tv := newTVEnvLive(t, nil)
	e := tv.libEnv
	tv.addSource("Провайдер")
	id := tv.firstExternal()
	list := func() string { return e.do("GET", "/api/channels", "", e.admin).Body.String() }
	list()
	if _, err := e.db.Exec(`UPDATE channels SET name='Переименованный' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if w := e.do("PUT", "/api/channels/last", `{"channelId":`+itoa(id)+`}`, e.admin); w.Code >= 300 {
		t.Fatalf("last: %d %s", w.Code, w.Body)
	}
	if got := list(); !strings.Contains(got, "Переименованный") {
		t.Fatalf("the old view was given out: %s", got)
	}
}
