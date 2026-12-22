package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/bgtask"
	"github.com/antresol-app/antresol/internal/db/dbtest"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/library"
)

func getAdmin(t *testing.T, deps Deps, path string, admin bool) (int, []byte) {
	t.Helper()
	r := chi.NewRouter()
	mountTasks(r, deps)
	req := httptest.NewRequest("GET", path, nil)
	req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: 1, Name: "a", IsAdmin: admin}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes()
}

// GET /api/admin/tasks: the admin's; the scan and every worker's progress
// in one answer, workers [] when there are none.
func TestTasks(t *testing.T) {
	t.Parallel()
	var tr bgtask.Tracker
	tr.Begin(3, 10)
	tr.Add(2)
	deps := Deps{Jobs: &library.Jobs{}, Background: []BackgroundTask{{ID: "trickplay", Progress: tr.Snapshot}}}
	if code, _ := getAdmin(t, deps, "/api/admin/tasks", false); code != http.StatusForbidden {
		t.Fatalf("not an admin: %d", code)
	}
	code, body := getAdmin(t, deps, "/api/admin/tasks", true)
	var out struct {
		Scan    *library.JobStatus `json:"scan"`
		Voclean *json.RawMessage   `json:"voclean"`
		Workers []struct {
			ID      string `json:"id"`
			Running bool   `json:"running"`
			Done    int    `json:"done"`
			Total   int    `json:"total"`
		} `json:"workers"`
	}
	if code != 200 || json.Unmarshal(body, &out) != nil {
		t.Fatalf("%d %s", code, body)
	}
	if out.Scan == nil || out.Voclean != nil || len(out.Workers) != 1 || out.Workers[0].ID != "trickplay" || !out.Workers[0].Running || out.Workers[0].Done != 5 || out.Workers[0].Total != 10 {
		t.Fatalf("%s", body)
	}
	_, body = getAdmin(t, Deps{}, "/api/admin/tasks", true)
	if string(body) != "{\"workers\":[],\"running\":[]}\n" {
		t.Fatalf("none: %s", body)
	}
}

// GET /api/admin/tasks says what each heavy task waits for: on its worker's
// row, the cleaned voice-overs' beside theirs; a task with no job in the
// queue has no field.
func TestTasksQueueStates(t *testing.T) {
	t.Parallel()
	conn, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	var tr bgtask.Tracker
	thursday := 4
	q := &fakeHeavy{states: map[string]heavy.State{
		heavy.Trickplay: {State: "window", StartsAt: "01:00"},
		heavy.Voclean:   {State: "window", StartsAt: "02:00", StartsDay: &thursday},
		heavy.Vofit:     {Urgent: true},
	}}
	deps := Deps{DB: conn, Voclean: &fakeVoclean{}, Heavy: q, Background: []BackgroundTask{
		{ID: heavy.Trickplay, Progress: tr.Snapshot}, {ID: heavy.Loudness, Progress: tr.Snapshot}, {ID: heavy.Vofit, Progress: tr.Snapshot}}}
	read := func() (workers map[string]string, voclean string, present bool) {
		t.Helper()
		code, body := getAdmin(t, deps, "/api/admin/tasks", true)
		var out struct {
			VocleanQueue json.RawMessage              `json:"vocleanQueue"`
			Workers      []map[string]json.RawMessage `json:"workers"`
		}
		if code != 200 || json.Unmarshal(body, &out) != nil {
			t.Fatalf("%d %s", code, body)
		}
		workers = map[string]string{}
		for _, w := range out.Workers {
			var id string
			if err := json.Unmarshal(w["id"], &id); err != nil {
				t.Fatal(err, string(body))
			}
			if _, ok := w["running"]; !ok {
				t.Fatalf("no progress: %s", body)
			}
			workers[id] = string(w["queue"])
		}
		return workers, string(out.VocleanQueue), out.VocleanQueue != nil
	}
	workers, voclean, _ := read()
	want := map[string]string{
		"trickplay": `{"state":"window","startsAt":"01:00"}`,
		"loudness":  "",
		"vofit":     `{"urgent":true}`,
	}
	if !maps.Equal(workers, want) {
		t.Fatalf("workers %v, want %v", workers, want)
	}
	if voclean != `{"state":"window","startsAt":"02:00","startsDay":4}` {
		t.Fatalf("voclean %s", voclean)
	}
	delete(q.states, heavy.Voclean)
	if _, voclean, present := read(); present {
		t.Fatalf("an idle voclean has a queue: %s", voclean)
	}
}

// GET /api/admin/health/network: any answer is reached (a 404 too), a
// refused connection is not.
func TestHealthNetwork(t *testing.T) {
	t.Parallel()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	defer up.Close()
	down := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	downURL := down.URL
	down.Close()
	deps := Deps{NetTargets: []NetTarget{{ID: "tmdb", Name: "TMDB", URL: up.URL}, {ID: "github", Name: "GitHub", URL: downURL}},
		NetClient: &http.Client{Timeout: 2 * time.Second}}
	code, body := getAdmin(t, deps, "/api/admin/health/network", true)
	var out []netResult
	if code != 200 || json.Unmarshal(body, &out) != nil || len(out) != 2 {
		t.Fatalf("%d %s", code, body)
	}
	if !out[0].OK || out[0].ID != "tmdb" || out[1].OK || out[1].Error == "" {
		t.Fatalf("%s", body)
	}
}
