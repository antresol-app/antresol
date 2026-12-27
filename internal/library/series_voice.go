package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/antresol-app/antresol/internal/voices"
)

const (
	// VoiceStay is how long a voice must play in an episode to be the
	// profile's habit of the series: shorter tries do not count.
	VoiceStay = 3 * time.Minute
	// MaxVoicePicks is how many picks are logged per profile and series.
	MaxVoicePicks = 50
	// VoiceSourceLibrary is the source of a pick made in a library file (an
	// addon's is its id).
	VoiceSourceLibrary = "library"
)

// VoicePick is a voice a profile played an episode of a series in.
type VoicePick struct {
	voices.Voice
	Season, Episode int
	// ByHand: the viewer chose it, the app did not.
	ByHand bool
	// Options are the names there were to choose from, when known.
	Options []string
	Source  string
}

// KeepSeriesVoice makes p the profile's habit of the series (by its TMDB id)
// and logs it, when it played for at least VoiceStay; else nothing is kept.
// The reports of one episode in one voice are one line of the log.
func (r *Repo) KeepSeriesVoice(ctx context.Context, userID, tmdbID int64, p VoicePick, played time.Duration) error {
	if played < VoiceStay || p.Name == "" || tmdbID <= 0 {
		return nil
	}
	if p.Options == nil {
		p.Options = []string{}
	}
	options, err := json.Marshal(p.Options)
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO series_voices(user_id, tmdb_id, voice, lang, dub, by_hand, options, source)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(user_id, tmdb_id) DO UPDATE SET voice=excluded.voice, lang=excluded.lang, dub=excluded.dub,
		  by_hand=excluded.by_hand, options=excluded.options, source=excluded.source,
		  updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now')`,
		userID, tmdbID, p.Name, p.Lang, p.Kind, p.ByHand, string(options), p.Source); err != nil {
		return err
	}
	// the newest line, when it is this episode in this voice, is updated; by
	// hand stays so
	var last int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM series_voice_picks WHERE id=(SELECT MAX(id) FROM series_voice_picks
		WHERE user_id=? AND tmdb_id=?) AND season=? AND episode=? AND voice=?`, userID, tmdbID, p.Season, p.Episode, p.Name).Scan(&last)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.ExecContext(ctx, `INSERT INTO series_voice_picks(user_id, tmdb_id, season, episode, voice, lang, dub, by_hand, options, source)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, userID, tmdbID, p.Season, p.Episode, p.Name, p.Lang, p.Kind, p.ByHand, string(options), p.Source)
	case err == nil:
		_, err = tx.ExecContext(ctx, `UPDATE series_voice_picks SET lang=?, dub=?, by_hand=MAX(by_hand, ?), options=?, source=?,
			updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id=?`, p.Lang, p.Kind, p.ByHand, string(options), p.Source, last)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM series_voice_picks WHERE user_id=? AND tmdb_id=? AND id NOT IN
		(SELECT id FROM series_voice_picks WHERE user_id=? AND tmdb_id=? ORDER BY id DESC LIMIT ?)`,
		userID, tmdbID, userID, tmdbID, MaxVoicePicks); err != nil {
		return err
	}
	return tx.Commit()
}

// SeriesHabit is the voice the profile goes on with in the series of a TMDB
// id; false when it has none.
func (r *Repo) SeriesHabit(ctx context.Context, userID, tmdbID int64) (voices.Voice, bool, error) {
	var v voices.Voice
	err := r.db.QueryRowContext(ctx, `SELECT voice, lang, dub FROM series_voices WHERE user_id=? AND tmdb_id=?`,
		userID, tmdbID).Scan(&v.Name, &v.Lang, &v.Kind)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	return v, err == nil, err
}
