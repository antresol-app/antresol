package api

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/voclean"
)

// vocleanBackfillKey stores «Обработать всю медиатеку» in the settings
// table ("1" on; no row or anything else: off).
const vocleanBackfillKey = "voclean_backfill"

// VocleanAdmin is the part of *voclean.Worker the admin's «Очищенные
// озвучки» uses.
type VocleanAdmin interface {
	Status(ctx context.Context) (voclean.Status, error)
	Recheck(ctx context.Context) (int, error)
	NotCleaned(ctx context.Context, limit int) ([]voclean.NotCleaned, int, error)
	Retry(ctx context.Context, fileID int64, voIndex int) (bool, error)
	RetryFailed(ctx context.Context) (int, error)
	Stated(ctx context.Context, limit int) ([]voclean.NotCleaned, int, error)
	SetLanguages(ctx context.Context, fileID int64, layout string, langs map[int]string, season bool) (int, error)
	Kick()
}

// LoadVocleanBackfill is «Обработать всю медиатеку» (voclean.Worker.Backfill):
// on, the old files are cleaned whenever nobody watches; off, when unset or
// unreadable, only in the window of the heavy tasks.
func LoadVocleanBackfill(ctx context.Context, conn *sql.DB) bool {
	v, _, err := db.GetSetting(ctx, conn, vocleanBackfillKey)
	if err != nil && ctx.Err() == nil {
		log.Printf("api: %s: %v", vocleanBackfillKey, err)
	}
	return v == "1"
}

type vocleanAPI struct {
	db *sql.DB
	w  VocleanAdmin
}

// vocleanView is GET /api/admin/voclean: the tracks by state and whether
// the whole library is processed now.
type vocleanView struct {
	voclean.Status
	Backfill bool `json:"backfill"`
}

// mountVoclean: «Очищенные озвучки» in the admin's server settings.
//
//   - GET /api/admin/voclean: vocleanView;
//   - POST /api/admin/voclean/backfill {on, recheck}: «Обработать всю
//     медиатеку» on or off; recheck: «Перепроверить неподходящие» (the not
//     eligible and given-up tracks measured again). Answers vocleanView;
//   - GET /api/admin/voclean/tracks: «Неподходящие дорожки», the tracks not
//     eligible or failed, each with its reason ({tracks: [voclean.NotCleaned],
//     stated: the files with a language stated, the same shape, left out
//     when there are none}). ?limit= (200) caps the no_language entries and
//     the stated ones; more and statedMore say how many were left out;
//   - POST /api/admin/voclean/files/{fileId}/languages
//     {layout, tracks: [{index, lang}], season}: «Указать язык» of a file's audio
//     tracks by ffprobe index (ISO 639-2; "" takes it back), with season for
//     the season's episodes of the same audio layout too. The files are not
//     changed. layout is the entry's: 409 when the file's tracks are others
//     by now, or while the optimizer swaps it. Answers {files: n};
//   - POST /api/admin/voclean/tracks/{fileId}/{voIndex}/retry: «Повторить» on
//     a failed track (204; 409 when it is not failed now);
//   - POST /api/admin/voclean/retry-failed: «Повторить все неудавшиеся»
//     ({retried: n}).
func mountVoclean(r chi.Router, deps Deps) {
	if deps.Voclean == nil || deps.DB == nil {
		return
	}
	v := &vocleanAPI{db: deps.DB, w: deps.Voclean}
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAdmin)
		r.Get("/api/admin/voclean", v.get)
		r.Post("/api/admin/voclean/backfill", v.backfill)
		r.Get("/api/admin/voclean/tracks", v.tracks)
		r.Post("/api/admin/voclean/tracks/{fileId}/{voIndex}/retry", v.retry)
		r.Post("/api/admin/voclean/retry-failed", v.retryFailed)
		r.Post("/api/admin/voclean/files/{fileId}/languages", v.languages)
	})
}

func (v *vocleanAPI) view(ctx context.Context) (vocleanView, error) {
	st, err := v.w.Status(ctx)
	return vocleanView{Status: st, Backfill: LoadVocleanBackfill(ctx, v.db)}, err
}

func (v *vocleanAPI) get(w http.ResponseWriter, r *http.Request) {
	out, err := v.view(r.Context())
	if err != nil {
		internalErr(w, r, "voclean status", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (v *vocleanAPI) backfill(w http.ResponseWriter, r *http.Request) {
	var body struct {
		On      bool `json:"on"`
		Recheck bool `json:"recheck"`
	}
	if !decode(w, r, &body) {
		return
	}
	ctx := r.Context()
	val := "0"
	if body.On {
		val = "1"
	}
	if err := db.PutSetting(ctx, v.db, vocleanBackfillKey, val); err != nil {
		internalErr(w, r, "voclean backfill", err)
		return
	}
	if body.Recheck {
		if _, err := v.w.Recheck(ctx); err != nil {
			internalErr(w, r, "voclean recheck", err)
			return
		}
	}
	v.w.Kick() // the queue read again with the new setting
	v.get(w, r)
}

// vocleanMaxLimit bounds ?limit= of the tracks.
const vocleanMaxLimit = 5000

func (v *vocleanAPI) tracks(w http.ResponseWriter, r *http.Request) {
	limit := voclean.ListLimit
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		limit = min(n, vocleanMaxLimit)
	}
	list, more, err := v.w.NotCleaned(r.Context(), limit)
	if err != nil {
		internalErr(w, r, "voclean tracks", err)
		return
	}
	if list == nil {
		list = []voclean.NotCleaned{}
	}
	stated, statedMore, err := v.w.Stated(r.Context(), limit)
	if err != nil {
		internalErr(w, r, "voclean stated", err)
		return
	}
	out := map[string]any{"tracks": list}
	if len(stated) > 0 {
		out["stated"] = stated
	}
	if more > 0 {
		out["more"] = more
	}
	if statedMore > 0 {
		out["statedMore"] = statedMore
	}
	writeJSON(w, http.StatusOK, out)
}

func (v *vocleanAPI) languages(w http.ResponseWriter, r *http.Request) {
	fileID, err := strconv.ParseInt(chi.URLParam(r, "fileId"), 10, 64)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, "Неверный запрос")
		return
	}
	var body struct {
		Layout string `json:"layout"`
		Tracks []struct {
			Index int    `json:"index"`
			Lang  string `json:"lang"`
		} `json:"tracks"`
		Season bool `json:"season"`
	}
	if !decode(w, r, &body) {
		return
	}
	langs := map[int]string{}
	for _, t := range body.Tracks {
		if _, twice := langs[t.Index]; twice {
			writeErr(w, r, http.StatusBadRequest, "Неверный запрос")
			return
		}
		langs[t.Index] = t.Lang
	}
	if body.Layout == "" {
		writeErr(w, r, http.StatusBadRequest, "Неверный запрос")
		return
	}
	n, err := v.w.SetLanguages(r.Context(), fileID, body.Layout, langs, body.Season)
	switch {
	case errors.Is(err, voclean.ErrNoFile):
		writeErr(w, r, http.StatusNotFound, "Файл не найден")
	case errors.Is(err, voclean.ErrChanged):
		writeErr(w, r, http.StatusConflict, "Дорожки файла изменились: укажите язык заново")
	case errors.Is(err, voclean.ErrBusy):
		writeErr(w, r, http.StatusConflict, "Файл сейчас заменяется оптимизацией, повторите чуть позже")
	case errors.Is(err, voclean.ErrBadLanguage):
		writeErr(w, r, http.StatusBadRequest, "Неверный запрос")
	case err != nil:
		internalErr(w, r, "voclean languages", err)
	default:
		writeJSON(w, http.StatusOK, map[string]int{"files": n})
	}
}

func (v *vocleanAPI) retry(w http.ResponseWriter, r *http.Request) {
	fileID, err1 := strconv.ParseInt(chi.URLParam(r, "fileId"), 10, 64)
	voIndex, err2 := strconv.Atoi(chi.URLParam(r, "voIndex"))
	if err1 != nil || err2 != nil {
		writeErr(w, r, http.StatusBadRequest, "Неверный запрос")
		return
	}
	ok, err := v.w.Retry(r.Context(), fileID, voIndex)
	if err != nil {
		internalErr(w, r, "voclean retry", err)
		return
	}
	if !ok {
		writeErr(w, r, http.StatusConflict, "Дорожка уже не в ошибках")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (v *vocleanAPI) retryFailed(w http.ResponseWriter, r *http.Request) {
	n, err := v.w.RetryFailed(r.Context())
	if err != nil {
		internalErr(w, r, "voclean retry failed", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"retried": n})
}
