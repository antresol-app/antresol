package api

import (
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/schedule"
)

// HeavyQueue is the part of *heavy.Scheduler the API uses: the queue of the
// heavy background tasks.
type HeavyQueue interface {
	// State is what a task does now.
	State(task string) heavy.State
	// RunNow puts a task's work before the new and old work of the queue until
	// Return or the end of its pass; tasks hurried so go one at a time, in the
	// order of the calls.
	RunNow(task string)
	Return(task string)
	// Window is when the old library may be processed.
	Window() schedule.Schedule
	SetWindow(schedule.Schedule)
}

// heavyView is GET /api/settings/heavy: the window, and the time zone its
// times of day are in, the server's, named as optimizeSettingsView names it.
type heavyView struct {
	Schedule  schedule.Schedule `json:"schedule"`
	TimeZone  string            `json:"timeZone"`
	UTCOffset string            `json:"utcOffset"`
}

// mountHeavy: «Настройки сервера → Тяжёлые задачи» and the buttons of
// «Задачи» (admin).
//
//   - GET /api/settings/heavy: heavyView;
//   - PUT /api/settings/heavy {"schedule": …}: validated, saved and in force
//     at once; answers heavyView;
//   - POST /api/admin/tasks/{id}/run: «Run Now» for one of heavy.Tasks
//     (ignored while the task has no pass under way); DELETE: back to the
//     schedule.
func mountHeavy(r chi.Router, deps Deps) {
	q := deps.Heavy
	if q == nil || deps.DB == nil {
		return
	}
	answer := func(w http.ResponseWriter) {
		zone, offset := serverZone(time.Local, os.Getenv("TZ"), time.Now())
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, heavyView{Schedule: q.Window(), TimeZone: zone, UTCOffset: offset})
	}
	// saving a window and putting it in force are one step: of two saves at
	// once, the stored one is the one in force
	var saving sync.Mutex
	save := func(r *http.Request, s schedule.Schedule) error {
		saving.Lock()
		defer saving.Unlock()
		if err := heavy.SaveWindow(r.Context(), deps.DB, s); err != nil {
			return err
		}
		q.SetWindow(s)
		return nil
	}
	forTask := func(do func(task string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "id")
			if !slices.Contains(heavy.Tasks, id) {
				writeErr(w, r, http.StatusNotFound, "Задача не найдена")
				return
			}
			do(id)
			w.WriteHeader(http.StatusNoContent)
		}
	}
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAdmin)
		r.Get("/api/settings/heavy", func(w http.ResponseWriter, _ *http.Request) { answer(w) })
		r.Put("/api/settings/heavy", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Schedule schedule.Schedule `json:"schedule"`
			}
			if !decode(w, r, &in) {
				return
			}
			if err := in.Schedule.Validate(); err != nil {
				writeErr(w, r, http.StatusBadRequest, err.Error())
				return
			}
			if err := save(r, in.Schedule); err != nil {
				internalErr(w, r, "heavy tasks window", err)
				return
			}
			answer(w)
		})
		r.Post("/api/admin/tasks/{id}/run", forTask(q.RunNow))
		r.Delete("/api/admin/tasks/{id}/run", forTask(q.Return))
	})
}
