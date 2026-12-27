package api

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/voices"
)

// The voice-over of library play (internal/voices). A progress report does not
// say which audio track plays, so the server takes it from what asked for it:
// the track POST /api/play answered with, and a choice by hand (PUT
// …/track-prefs; an app may switch tracks without a new play). The reports
// that follow count the time played in it; from library.VoiceStay it is the
// profile's habit of the series. Kept in memory: a restart starts the count
// anew.

const (
	// voicePlayLife is how long a play is followed with no report.
	voicePlayLife = 12 * time.Hour
	maxVoicePlays = 1000
)

type voicePlayKey struct{ user, item int64 }

type voicePlay struct {
	series int64 // the series' TMDB id
	pick   library.VoicePick
	played time.Duration
	posMs  int64
	at     time.Time
}

type voicePlays struct {
	mu sync.Mutex
	m  map[voicePlayKey]*voicePlay
}

func sameVoice(a, b voices.Voice) bool {
	return voices.Key(a.Name) == voices.Key(b.Name) && a.Lang == b.Lang
}

// start follows a play that began; the same voice as before goes on counting.
func (v *voicePlays) start(k voicePlayKey, next voicePlay) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if old := v.m[k]; old != nil && sameVoice(old.pick.Voice, next.pick.Voice) && next.at.Sub(old.at) < voicePlayLife {
		next.played, next.pick.ByHand = old.played, old.pick.ByHand
	}
	if v.m == nil || len(v.m) >= maxVoicePlays {
		v.m = map[voicePlayKey]*voicePlay{}
	}
	v.m[k] = &next
}

// choose is a track picked by hand in a play that is followed.
func (v *voicePlays) choose(k voicePlayKey, to voices.Voice) {
	v.mu.Lock()
	defer v.mu.Unlock()
	p := v.m[k]
	if p == nil {
		return
	}
	if !sameVoice(p.pick.Voice, to) {
		p.pick.Voice, p.played = to, 0
	}
	p.pick.ByHand = true
}

// report counts the time played to a position: the way forward since the last
// one, unless it is more than could have played (a seek).
func (v *voicePlays) report(k voicePlayKey, posMs int64, now time.Time) (voicePlay, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	p := v.m[k]
	if p == nil || now.Sub(p.at) >= voicePlayLife {
		return voicePlay{}, false
	}
	delta := time.Duration(posMs-p.posMs) * time.Millisecond
	if delta > 0 && delta <= 2*min(now.Sub(p.at), 30*time.Second)+5*time.Second {
		p.played += delta
	}
	p.posMs, p.at = posMs, now
	return *p, true
}

// trackVoice is the voice an audio track of tracks plays: a cleaned one's is
// that of the track it was made from; an external file's is named by its
// studio. The zero Voice: the track names none.
func trackVoice(tracks []AudioTrack, t AudioTrack) voices.Voice {
	if t.Kind == media.KindCleaned && t.CleanedFrom != nil {
		for _, base := range tracks {
			if base.Index == *t.CleanedFrom {
				t = base
				break
			}
		}
	}
	return namedTrack(t.Lang, t.Title, t.Studio)
}

// namedTrack is the voice of a track by its language tag, title and studio. A
// Cyrillic name with no language tag is Russian or, by its own letters,
// Ukrainian, as the players read it.
func namedTrack(tag, title, studio string) voices.Voice {
	name := title
	if studio != "" {
		name = studio
	}
	if !voices.Named(name) {
		return voices.Voice{}
	}
	lang := voices.Lang(tag)
	if lang == "" && strings.ContainsFunc(name, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) }) {
		lang = "ru"
		if strings.ContainsAny(strings.ToLower(name), "іїєґ") {
			lang = "uk"
		}
	}
	return voices.Of(name, lang, voices.Of(title, "", "").Kind)
}

// episodeSeries is the TMDB id of an episode's series (0: none).
func (h *lib) episodeSeries(ctx context.Context, it library.Item) (int64, error) {
	if it.Kind != library.KindEpisode {
		return 0, nil
	}
	sid, err := h.seriesOf(ctx, it)
	if err != nil || sid == 0 {
		return 0, err
	}
	s, err := h.Library.Item(ctx, sid)
	if err != nil {
		return 0, err
	}
	return s.TmdbID, nil
}

// followVoice notes the track a play of an episode starts in (not a kid's).
func (h *lib) followVoice(ctx context.Context, u auth.User, it library.Item, tracks []AudioTrack, audioIndex int, startSec float64) {
	if u.IsKid || it.Kind != library.KindEpisode {
		return
	}
	series, err := h.episodeSeries(ctx, it)
	if err != nil {
		log.Printf("api: voice of item %d: %v", it.ID, err)
	}
	if series <= 0 {
		return
	}
	next := voicePlay{series: series, posMs: int64(startSec * 1000), at: time.Now(),
		pick: library.VoicePick{Season: it.SeasonNo, Episode: it.EpisodeNo, Source: library.VoiceSourceLibrary}}
	for _, t := range tracks {
		if t.Kind == media.KindCleaned {
			continue // the same voice as its base
		}
		if v := trackVoice(tracks, t); v.Name != "" {
			next.pick.Options = append(next.pick.Options, v.Name)
		}
	}
	for _, t := range tracks {
		if t.Index == audioIndex {
			next.pick.Voice = trackVoice(tracks, t)
		}
	}
	h.voicePlays.start(voicePlayKey{auth.HistoryID(ctx), it.ID}, next)
}

// voiceProgress counts a live progress report of an item that is followed and
// keeps the voice once it has played long enough.
func (h *lib) voiceProgress(ctx context.Context, itemID, posMs int64) {
	uid := auth.HistoryID(ctx)
	p, ok := h.voicePlays.report(voicePlayKey{uid, itemID}, posMs, time.Now())
	if !ok {
		return
	}
	if err := h.Library.KeepSeriesVoice(ctx, uid, p.series, p.pick, p.played); err != nil {
		log.Printf("api: keep voice of item %d: %v", itemID, err) // the position is saved
	}
}

// habitTrack is the track of an episode's file in the voice the profile goes on
// with in its series, the file's default one first; nil: no habit, or no such
// track.
func (h *lib) habitTrack(ctx context.Context, it library.Item) (*library.TrackChoice, error) {
	series, err := h.episodeSeries(ctx, it)
	if err != nil || series <= 0 {
		return nil, err
	}
	habit, ok, err := h.Library.SeriesHabit(ctx, auth.HistoryID(ctx), series)
	if err != nil || !ok {
		return nil, err
	}
	files, err := h.Library.FilesOf(ctx, it.ID)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	f := files[0]
	p, err := h.probe(ctx, f)
	if err != nil {
		log.Printf("api: probe file %d for its voices: %v", f.ID, err)
		return nil, nil // the play says what is wrong with the file
	}
	tracks := withExternalAudio(audioTracks(p), h.externalAudio(ctx, f, p.DurationMs, p.StartMs))
	if t := trackIn(tracks, habit); t != nil {
		return &library.TrackChoice{Lang: t.Lang, Title: t.Title}, nil
	}
	return nil, nil
}

// trackIn is the titled track in the voice, the file's default one first; a
// cleaned version stands behind its base. nil: none.
func trackIn(tracks []AudioTrack, v voices.Voice) *AudioTrack {
	var found *AudioTrack
	for i, t := range tracks {
		if t.Kind == media.KindCleaned || t.Title == "" || !voices.Same(v, trackVoice(tracks, t)) {
			continue
		}
		if found == nil || t.Default {
			found = &tracks[i]
		}
	}
	return found
}

// trackLike is the track a choice remembered for a series means in another of
// its episodes: the same title, else the same voice; a choice with no title is
// its language. nil: none.
func trackLike(tracks []AudioTrack, want library.TrackChoice) *AudioTrack {
	var found *AudioTrack
	for i, t := range tracks {
		if t.Kind == media.KindCleaned || !strings.EqualFold(t.Title, want.Title) || t.Lang != want.Lang || (t.Title == "" && t.Lang == "") {
			continue
		}
		if found == nil || t.Default {
			found = &tracks[i]
		}
	}
	if v := namedTrack(want.Lang, want.Title, ""); found == nil && v.Name != "" {
		found = trackIn(tracks, v)
	}
	if found == nil || want.Kind != media.KindCleaned {
		return found
	}
	for i, t := range tracks {
		if t.Kind == media.KindCleaned && t.CleanedFrom != nil && *t.CleanedFrom == found.Index {
			return &tracks[i]
		}
	}
	return found
}

// seriesTrack is the index of the track an episode starts in when the request
// names none: the one remembered for the series, else the one in the voice the
// profile goes on with (not a kid's), as /track-prefs tells the players that
// choose themselves. -1: the file's default.
func (h *lib) seriesTrack(ctx context.Context, u auth.User, it library.Item, tracks []AudioTrack) int {
	if it.Kind != library.KindEpisode || len(tracks) < 2 {
		return -1
	}
	t, err := h.seriesTrackOf(ctx, u, it, tracks)
	if err != nil {
		log.Printf("api: series track of item %d: %v", it.ID, err) // it plays all the same
	}
	if t == nil {
		return -1
	}
	return t.Index
}

func (h *lib) seriesTrackOf(ctx context.Context, u auth.User, it library.Item, tracks []AudioTrack) (*AudioTrack, error) {
	sid, err := h.seriesOf(ctx, it)
	if err != nil || sid <= 0 {
		return nil, err
	}
	st, _, err := h.Library.SeriesTracks(ctx, u.ID, sid)
	if err != nil {
		return nil, err
	}
	if st.Audio != nil {
		return trackLike(tracks, *st.Audio), nil
	}
	if u.IsKid {
		return nil, nil
	}
	series, err := h.episodeSeries(ctx, it)
	if err != nil || series <= 0 {
		return nil, err
	}
	habit, ok, err := h.Library.SeriesHabit(ctx, auth.HistoryID(ctx), series)
	if err != nil || !ok {
		return nil, err
	}
	return trackIn(tracks, habit), nil
}
