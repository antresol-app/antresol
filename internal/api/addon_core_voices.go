package api

import (
	"net/http"
	"slices"
	"time"

	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/voices"
	"github.com/go-chi/chi/v5"
)

// The core API's voice-over memory (progress): an addon that plays episodes
// itself reports the voice they played in, and asks which of a source's
// voices a profile goes on with (internal/voices).

const (
	maxVoiceOptions = 100
	addonVoiceBody  = 64 << 10
)

func mountAddonCoreVoices(r chi.Router, a *addonsAPI) {
	r.Post("/voices/watched", a.coreVoiceWatched)
	r.Post("/voices/match", a.coreVoiceMatch)
}

// voiceIn is a voice as an addon names it.
type voiceIn struct {
	Voice string `json:"voice"`
	Lang  string `json:"lang"`
	// Dub: dub | multi | single | original | "" (unknown: read from the name).
	Dub string `json:"dub"`
}

func (v voiceIn) voice() voices.Voice { return voices.Of(v.Voice, v.Lang, v.Dub) }

// seriesHidden reports whether the library has the series over the profile's
// limit; then the answer is written.
func (a *addonsAPI) seriesHidden(w http.ResponseWriter, r *http.Request, rating string, tmdbID int64) bool {
	if rating == "" {
		return false
	}
	ids, err := a.lib.ItemIDsByTMDB(r.Context(), library.KindSeries, []int64{tmdbID})
	if err != nil {
		libFail(w, r, err)
		return true
	}
	id, ok := ids[tmdbID]
	if !ok {
		return false
	}
	it, err := a.lib.Item(r.Context(), id)
	if err != nil {
		libFail(w, r, err)
		return true
	}
	visible, err := a.lib.Visible(r.Context(), rating, it)
	if err != nil {
		libFail(w, r, err)
		return true
	}
	if !visible {
		writeErr(w, r, http.StatusNotFound, msgAddonNoItem)
		return true
	}
	return false
}

// coreVoiceWatched is POST /voices/watched {userId, kind, tmdbId, season,
// episode, voice, lang, dub, byHand, options, playedMs} → 204 (progress): the
// profile played playedMs of an episode in this voice, in one go. From
// library.VoiceStay it is the profile's habit of the series; less, a movie or
// an unnamed voice changes nothing.
func (a *addonsAPI) coreVoiceWatched(w http.ResponseWriter, r *http.Request) {
	in, ok := a.callingAddon(w, r, "progress")
	if !ok || !a.voicesReady(w, r) {
		return
	}
	var body struct {
		UserID   int64  `json:"userId"`
		Kind     string `json:"kind"`
		TMDBID   int64  `json:"tmdbId"`
		Season   int    `json:"season"`
		Episode  int    `json:"episode"`
		ByHand   bool   `json:"byHand"`
		PlayedMs int64  `json:"playedMs"`
		voiceIn
		Options []string `json:"options"`
	}
	if !decodeMax(w, r, &body, addonVoiceBody) {
		return
	}
	if (body.Kind != library.KindSeries && body.Kind != library.KindMovie) || body.TMDBID <= 0 || body.Season < 0 || body.Episode < 0 || body.PlayedMs < 0 {
		badRequest(w, r)
		return
	}
	u, ok := a.progressUser(w, r, body.UserID)
	if !ok {
		return
	}
	if body.Kind == library.KindMovie {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if a.seriesHidden(w, r, u.RatingLimit(), body.TMDBID) {
		return
	}
	pick := library.VoicePick{Voice: body.voice(), Season: body.Season, Episode: body.Episode, ByHand: body.ByHand, Source: in.ID}
	for _, o := range body.Options[:min(len(body.Options), maxVoiceOptions)] {
		if name := voices.Of(o, "", "").Name; name != "" {
			pick.Options = append(pick.Options, name)
		}
	}
	played := time.Duration(min(body.PlayedMs, (24*time.Hour).Milliseconds())) * time.Millisecond
	if err := a.lib.KeepSeriesVoice(r.Context(), u.ID, body.TMDBID, pick, played); err != nil {
		libFail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// coreVoiceMatch is POST /voices/match {userId, tmdbId, voices: [{voice,
// lang, dub}]} → {"habit": {voice, lang, dub} | null, "index": n}
// (progress): the voice the profile goes on with in the series and the place
// of the first of voices that is it (-1: none, or no habit).
func (a *addonsAPI) coreVoiceMatch(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.callingAddon(w, r, "progress"); !ok || !a.voicesReady(w, r) {
		return
	}
	var body struct {
		UserID int64     `json:"userId"`
		TMDBID int64     `json:"tmdbId"`
		Voices []voiceIn `json:"voices"`
	}
	if !decodeMax(w, r, &body, addonVoiceBody) {
		return
	}
	if body.TMDBID <= 0 || len(body.Voices) > maxVoiceOptions {
		badRequest(w, r)
		return
	}
	u, ok := a.progressUser(w, r, body.UserID)
	if !ok || a.seriesHidden(w, r, u.RatingLimit(), body.TMDBID) {
		return
	}
	habit, ok, err := a.lib.SeriesHabit(r.Context(), u.ID, body.TMDBID)
	if err != nil {
		libFail(w, r, err)
		return
	}
	out := struct {
		Habit *voiceIn `json:"habit"`
		Index int      `json:"index"`
	}{Index: -1}
	if ok {
		out.Habit = &voiceIn{Voice: habit.Name, Lang: habit.Lang, Dub: habit.Kind}
		out.Index = slices.IndexFunc(body.Voices, func(v voiceIn) bool { return voices.Same(habit, v.voice()) })
	}
	writeJSON(w, http.StatusOK, out)
}

// voicesReady: the server has profiles and a library (503).
func (a *addonsAPI) voicesReady(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case a.users == nil:
		writeErr(w, r, http.StatusServiceUnavailable, "Профили недоступны")
	case a.lib == nil:
		writeErr(w, r, http.StatusServiceUnavailable, addons.ErrNoLibrary.Error())
	default:
		return true
	}
	return false
}
