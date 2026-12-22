package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/schedule"
)

// fakeHeavy is a queue with the states a test gives it; it records «Run Now»
// and «Back to Schedule».
type fakeHeavy struct {
	states map[string]heavy.State
	calls  []string
	window schedule.Schedule
}

func (f *fakeHeavy) State(task string) heavy.State { return f.states[task] }
func (f *fakeHeavy) RunNow(task string)            { f.calls = append(f.calls, "run "+task) }
func (f *fakeHeavy) Return(task string)            { f.calls = append(f.calls, "return "+task) }
func (f *fakeHeavy) Window() schedule.Schedule     { return f.window }
func (f *fakeHeavy) SetWindow(w schedule.Schedule) { f.window = w }

// newHeavyEnv is the whole router with q as its queue.
func newHeavyEnv(t *testing.T, q HeavyQueue) *libEnv {
	return newLibEnvWith(t, func(d *Deps, conn *sql.DB) { d.DB, d.Heavy = conn, q })
}

type heavySettings struct {
	Schedule  schedule.Schedule `json:"schedule"`
	TimeZone  string            `json:"timeZone"`
	UTCOffset string            `json:"utcOffset"`
}

func heavyAnswer(t *testing.T, w *httptest.ResponseRecorder) heavySettings {
	t.Helper()
	var v heavySettings
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return v
}

// GET and PUT /api/settings/heavy: none at first; a saved window is stored,
// in force at once and answered back, with the server's time zone as the
// optimizer's settings name it: its IANA name and its offset.
func TestHeavySettingsRoundTrip(t *testing.T) {
	t.Parallel()
	q := &heavy.Scheduler{}
	e := newHeavyEnv(t, q)
	zone, offset := serverZone(time.Local, os.Getenv("TZ"), time.Now())
	zoned := func(v heavySettings) bool { return v.TimeZone == zone && v.UTCOffset == offset }

	w := e.do("GET", "/api/settings/heavy", "", e.admin)
	got := heavyAnswer(t, w)
	if got.Schedule.Mode != "now" || !zoned(got) || !strings.HasPrefix(got.UTCOffset, "UTC") ||
		!strings.Contains(w.Body.String(), `"timeZone":`) || !strings.Contains(w.Body.String(), `"windows":[]`) {
		t.Fatalf("at first: %s", w.Body)
	}

	night := schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{0, 6}, From: "01:00", To: "07:00"}}}
	body := `{"schedule":{"mode":"windows","windows":[{"days":[0,6],"from":"01:00","to":"07:00"}]}}`
	got = heavyAnswer(t, e.do("PUT", "/api/settings/heavy", body, e.admin))
	if !reflect.DeepEqual(got.Schedule, night) || !zoned(got) {
		t.Fatalf("saved: %+v", got)
	}
	if in := q.Window(); !reflect.DeepEqual(in, night) {
		t.Fatalf("in force: %+v", in)
	}
	if stored, err := heavy.LoadWindow(t.Context(), e.db); err != nil || !reflect.DeepEqual(stored, night) {
		t.Fatalf("stored: %+v %v", stored, err)
	}
	if got := heavyAnswer(t, e.do("GET", "/api/settings/heavy", "", e.admin)); !reflect.DeepEqual(got.Schedule, night) {
		t.Fatalf("read again: %+v", got)
	}

	// back to «whenever nobody watches»: the windows are a list, never null
	w = e.do("PUT", "/api/settings/heavy", `{"schedule":{"mode":"now"}}`, e.admin)
	if got := heavyAnswer(t, w); got.Schedule.Mode != "now" || !strings.Contains(w.Body.String(), `"windows":[]`) {
		t.Fatalf("now: %s", w.Body)
	}
	if q.Window().Mode != "now" {
		t.Fatalf("in force: %+v", q.Window())
	}
}

// A window that cannot be: 400 with the reason, nothing saved, nothing
// changed.
func TestHeavySettingsInvalid(t *testing.T) {
	t.Parallel()
	q := &fakeHeavy{window: schedule.Schedule{Mode: "now"}}
	e := newHeavyEnv(t, q)
	for _, body := range []string{
		`{"schedule":{"mode":"windows","windows":[]}}`,
		`{"schedule":{"mode":"windows","windows":[{"days":[1],"from":"1:00","to":"07:00"}]}}`,
		`{"schedule":{"mode":"later"}}`,
		`{}`,
		`not json`,
	} {
		w := e.do("PUT", "/api/settings/heavy", body, e.admin)
		var v struct {
			Error string `json:"error"`
		}
		if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Error == "" {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if _, saved, err := db.GetSetting(t.Context(), e.db, heavy.WindowKey); err != nil || saved {
		t.Fatalf("saved %v %v", saved, err)
	}
	if q.window.Mode != "now" {
		t.Fatalf("in force: %+v", q.window)
	}
}

// The window and «Run Now» are the admin's.
func TestHeavyAdminOnly(t *testing.T) {
	t.Parallel()
	q := &fakeHeavy{}
	e := newHeavyEnv(t, q)
	member := e.login(`{"name":"Маша"}`)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/settings/heavy", ""},
		{"PUT", "/api/settings/heavy", `{"schedule":{"mode":"now"}}`},
		{"POST", "/api/admin/tasks/trickplay/run", ""},
		{"DELETE", "/api/admin/tasks/trickplay/run", ""},
	} {
		if w := e.do(c.method, c.path, c.body, member); w.Code != http.StatusForbidden {
			t.Errorf("%s %s as a member: %d", c.method, c.path, w.Code)
		}
		if w := e.do(c.method, c.path, c.body, nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s signed out: %d", c.method, c.path, w.Code)
		}
	}
	if len(q.calls) != 0 || q.window.Mode != "" {
		t.Fatalf("done all the same: %v %+v", q.calls, q.window)
	}
}

// POST and DELETE /api/admin/tasks/{id}/run: «Run Now» and «Back to
// Schedule» of a heavy task; any other id is not found.
func TestTasksRunNowAndReturn(t *testing.T) {
	t.Parallel()
	q := &fakeHeavy{}
	e := newHeavyEnv(t, q)
	var want []string
	for _, id := range heavy.Tasks {
		for _, c := range []struct{ method, call string }{{"POST", "run "}, {"DELETE", "return "}} {
			if w := e.do(c.method, "/api/admin/tasks/"+id+"/run", "", e.admin); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
				t.Fatalf("%s %s: %d %s", c.method, id, w.Code, w.Body)
			}
			want = append(want, c.call+id)
		}
	}
	if !slices.Equal(q.calls, want) {
		t.Fatalf("calls %v, want %v", q.calls, want)
	}
	for _, id := range []string{"scan", "nothing", "Trickplay"} {
		for _, method := range []string{"POST", "DELETE"} {
			if w := e.do(method, "/api/admin/tasks/"+id+"/run", "", e.admin); w.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d", method, id, w.Code)
			}
		}
	}
	if len(q.calls) != len(want) {
		t.Fatalf("an unknown task reached the queue: %v", q.calls[len(want):])
	}
}

// A server without a queue has none of these routes.
func TestHeavyNone(t *testing.T) {
	t.Parallel()
	e := newLibEnvWith(t, func(d *Deps, conn *sql.DB) { d.DB = conn })
	if w := e.do("GET", "/api/settings/heavy", "", e.admin); w.Code != http.StatusNotFound {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
