package api

import (
	"context"
	"database/sql"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/voclean"
)

// «Усиление диалогов»: the speech of the track played louder, the rest
// quieter (media.Dialogue). A 5.1 or 7.1 track is mixed as it plays; a
// stereo one from its dialogue track (voclean), made in the background once
// it is asked for: until then the track plays as it is ("preparing").

// dialogueSettingsKey stores DialogueSettings in the settings table.
const dialogueSettingsKey = "dialogue"

// DialogueGains are the gains of one way, in dB.
type DialogueGains struct {
	Speech float64 `json:"speech"`
	Other  float64 `json:"other"`
}

func (g DialogueGains) valid() bool {
	return g.Speech >= 0 && g.Speech <= 12 && g.Other >= -20 && g.Other <= 0
}

// DialogueSettings are the server's gains: Surround of a track with a centre
// channel, Stereo of one whose speech the model isolates.
type DialogueSettings struct {
	Surround DialogueGains `json:"surround"`
	Stereo   DialogueGains `json:"stereo"`
}

var defaultDialogue = DialogueSettings{Surround: DialogueGains{6, -6}, Stereo: DialogueGains{4, -9}}

// loadDialogue is the stored settings, the defaults where there are none.
func loadDialogue(ctx context.Context, conn *sql.DB) DialogueSettings {
	s := defaultDialogue
	if conn == nil {
		return s
	}
	if _, err := db.GetJSON(ctx, conn, dialogueSettingsKey, &s); err != nil {
		if ctx.Err() == nil {
			log.Printf("api: %s: %v", dialogueSettingsKey, err)
		}
		return defaultDialogue
	}
	if !s.Surround.valid() {
		s.Surround = defaultDialogue.Surround
	}
	if !s.Stereo.valid() {
		s.Stereo = defaultDialogue.Stereo
	}
	return s
}

// mountDialogue: GET and PUT /api/settings/dialogue {surround, stereo}
// (admin); a change is heard from the next play or seek.
func mountDialogue(r chi.Router, conn *sql.DB) {
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAdmin)
		r.Get("/api/settings/dialogue", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, loadDialogue(r.Context(), conn))
		})
		r.Put("/api/settings/dialogue", func(w http.ResponseWriter, r *http.Request) {
			s := loadDialogue(r.Context(), conn)
			if !decode(w, r, &s) {
				return
			}
			if !s.Surround.valid() || !s.Stereo.valid() {
				writeErr(w, r, http.StatusBadRequest, "Усиление речи — от 0 до 12 дБ, остального звука — от −20 до 0 дБ")
				return
			}
			if err := db.PutJSON(r.Context(), conn, dialogueSettingsKey, s); err != nil {
				internalErr(w, r, "dialogue settings", err)
				return
			}
			writeJSON(w, http.StatusOK, s)
		})
	})
}

// DialogueTracks makes the dialogue tracks (*voclean.Worker).
type DialogueTracks interface {
	CanDialogue() bool
	AskDialogue(ctx context.Context, fileID int64, idx int, path string) error
}

// dialogueView is "dialogue" of a play's answer: the switch of the track
// played (absent: it cannot be enhanced here).
type dialogueView struct {
	On bool `json:"on"`
	// State: ready (it is heard while On), or preparing: the track plays as
	// it is until its dialogue track is made; off: made once switched on.
	State string `json:"state"`
}

// enhanceDialogue applies the profile's switch to the decision d of a play
// request: in.EnhanceDialogue on or off (kept as the profile's), auto (the
// profile's); "", a client without the switch: nothing. f: the library file
// (nil: an addon's input, whose stereo tracks have no dialogue tracks).
func (h *lib) enhanceDialogue(r *http.Request, in playRequest, f *library.File, p media.ProbeResult, caps media.ClientCaps, ext []extAudio,
	pick audioPick, burned int, d media.Decision) (media.Decision, *dialogueView) {
	if in.EnhanceDialogue == "" || h.Library == nil || d.AudioIndex < 0 || d.Unplayable != "" {
		return d, nil
	}
	ctx, uid := r.Context(), userOf(r).ID
	on, err := h.Library.EnhanceDialogue(ctx, uid)
	if want := in.EnhanceDialogue == "on"; err == nil && in.EnhanceDialogue != "auto" && want != on {
		on, err = want, h.Library.SetEnhanceDialogue(ctx, uid, want)
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("api: enhance dialogue of profile %d: %v", uid, err)
		}
		return d, nil
	}
	var track media.AudioStream
	if pick.pos >= 0 {
		track = ext[pick.pos].stream
	} else {
		for _, a := range p.Audio {
			if a.Index == d.AudioIndex {
				track = a
			}
		}
	}
	gains := loadDialogue(ctx, h.DB)
	boost := func(d media.Decision, ch int, g DialogueGains) media.Decision {
		return media.WithDialogue(d, p, caps, media.Dialogue{Channels: ch, SpeechDB: g.Speech, OtherDB: g.Other},
			func(q media.ProbeResult) media.Decision { return media.Decide(q, caps, track.Index) })
	}
	if media.HasCentre(track.Channels) {
		if on {
			d = boost(d, track.Channels, gains.Surround)
		}
		return d, &dialogueView{On: on, State: "ready"}
	}
	if f == nil || h.DB == nil || !voclean.CanSplit(track.Channels) {
		return d, nil
	}
	idx, path := track.Index, ""
	if pick.pos >= 0 {
		path = ext[pick.pos].path
		idx = voclean.ExternalIndex(path)
	}
	made, err := voclean.Dialogue(ctx, h.DB, f.ID, idx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("api: dialogue track of file %d: %v", f.ID, err)
		}
		return d, nil
	}
	if made == nil {
		if h.Dialogues == nil || !h.Dialogues.CanDialogue() {
			return d, nil
		}
		if !on {
			return d, &dialogueView{State: "off"}
		}
		if err := h.Dialogues.AskDialogue(ctx, f.ID, idx, path); err != nil {
			log.Printf("api: ask for the dialogue track of file %d: %v", f.ID, err)
			return d, nil
		}
		return d, &dialogueView{On: true, State: "preparing"}
	}
	if on {
		e := media.ExternalAudio{Path: made.Path, Stream: media.AudioStream{Codec: "eac3", Lang: track.Lang, Title: track.Title, Channels: 3},
			OffsetMs: made.OffsetMs(p.StartMs)}
		if pick.pos >= 0 { // on that file's own timeline
			e.OffsetMs, e.Tempo = ext[pick.pos].offsetMs, ext[pick.pos].tempo
		}
		d = boost(media.DecideExternalAudio(p, caps, e, burned), 3, gains.Stereo)
	}
	return d, &dialogueView{On: on, State: "ready"}
}
