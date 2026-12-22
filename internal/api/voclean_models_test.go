package api

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/localmodels"
)

type fakeAudioModels struct {
	st      localmodels.Status
	deleted int
	busy    bool
}

func (f *fakeAudioModels) Status() localmodels.Status { return f.st }
func (f *fakeAudioModels) SetOn(_ context.Context, on bool) error {
	if on && f.st.Problem != "" {
		return localmodels.ErrUnavailable
	}
	f.st.On = on
	return nil
}
func (f *fakeAudioModels) Delete(context.Context) error {
	if f.busy {
		return localmodels.ErrInUse
	}
	if f.st.On {
		return localmodels.ErrOn
	}
	f.deleted++
	return nil
}

func TestVocleanAudioModels(t *testing.T) {
	t.Parallel()
	f := &fakeAudioModels{st: localmodels.Status{State: "absent", Total: 100}}
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.DB = db; d.Voclean = &fakeVoclean{}; d.AudioModels = f })
	if w := e.do("GET", "/api/admin/voclean", "", e.admin); !strings.Contains(w.Body.String(), `"models":{"on":false,"state":"absent","done":0,"total":100,"stored":0}`) {
		t.Fatal(w.Body)
	}
	if w := e.do("POST", "/api/admin/voclean/models", `{"on":true}`, e.admin); w.Code != 200 || !f.st.On {
		t.Fatal(w.Code, w.Body)
	}
	if w := e.do("DELETE", "/api/admin/voclean/models", "", e.admin); w.Code != 409 || f.deleted != 0 {
		t.Fatal(w.Code, w.Body)
	}
	if w := e.do("POST", "/api/admin/voclean/models", `{"on":false}`, e.admin); w.Code != 200 || f.st.On {
		t.Fatal(w.Code, w.Body)
	}
	f.busy = true
	if w := e.do("DELETE", "/api/admin/voclean/models", "", e.admin); w.Code != 409 || f.deleted != 0 {
		t.Fatal(w.Code, w.Body)
	}
	f.busy = false
	if w := e.do("DELETE", "/api/admin/voclean/models", "", e.admin); w.Code != 200 || f.deleted != 1 {
		t.Fatal(w.Code, w.Body)
	}
	f.st.Problem = localmodels.ProblemNoHelper
	if w := e.do("POST", "/api/admin/voclean/models", `{"on":true}`, e.admin); w.Code != 409 {
		t.Fatal(w.Code, w.Body)
	}
	kid := e.kid("")
	if w := e.do("POST", "/api/admin/voclean/models", `{"on":true}`, kid); w.Code != 403 {
		t.Fatal(w.Code)
	}
}
