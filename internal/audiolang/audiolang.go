// Package audiolang holds the languages of audio tracks that say none (or say
// it wrong), stated by an admin or detected, and lays them over a file's
// probe. The media file is never changed: they live in the audio_lang table
// and is written into files.probe_json wherever a probe is stored, so every
// reader of the probe (the player's track list, the profile's language, the
// cleaned voice-overs, the optimizer) gets it with no change of its own.
package audiolang

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// codes are the ISO 639-2 codes a language may be stated as, in the
// bibliographic form Matroska and ffmpeg use; aliases are their
// terminological forms, taken too and stored as the former.
var codes = map[string]bool{}

var aliases = map[string]string{
	"deu": "ger", "fra": "fre", "zho": "chi", "nld": "dut", "ces": "cze", "ell": "gre",
	"ron": "rum", "kat": "geo", "hye": "arm", "fas": "per",
}

func init() {
	for _, c := range strings.Fields(`rus eng ukr bel kaz ger fre spa ita por pol dut swe nor dan fin cze slo
		hun rum bul srp hrv slv gre tur heb ara per hin tha vie ind may jpn chi kor geo arm aze uzb tgk kir
		tat mon lav lit est ice gle lat`) {
		codes[c] = true
	}
}

// Code is lang as it is stored ("DEU" → "ger"); false when it is not a
// language that can be stated.
func Code(lang string) (string, bool) {
	l := strings.ToLower(strings.TrimSpace(lang))
	if a := aliases[l]; a != "" {
		l = a
	}
	return l, codes[l]
}

// Layout is what a statement is tied to: the file's audio streams in order,
// each with the file's OWN language tag (not a stated one, so a statement
// still matches once it is laid over, and after a rescan). The tags keep a
// statement off a file that says its languages itself: a tagged episode of the
// same season, or a replacement properly tagged. The stream indices are part
// of it, since a statement is keyed by one.
func Layout(audio []media.AudioStream) string {
	type stream struct {
		I  int    `json:"i"`
		C  string `json:"c"`
		Ch int    `json:"ch"`
		T  string `json:"t,omitempty"`
		L  string `json:"l,omitempty"`
	}
	s := make([]stream, len(audio))
	for i, a := range audio {
		own := a.Lang
		if a.Stated {
			own = a.FileLang
		}
		if Untagged(own) {
			own = ""
		}
		s[i] = stream{a.Index, a.Codec, a.Channels, a.Title, strings.ToLower(strings.TrimSpace(own))}
	}
	b, _ := json.Marshal(s)
	return string(b)
}

// Token is Layout in short, for a client to say which layout it was shown.
func Token(audio []media.AudioStream) string {
	h := sha256.Sum256([]byte(Layout(audio)))
	return hex.EncodeToString(h[:12])
}

// The sources of a statement. A manual one is a person's word: it wins over a
// detected one, which never overwrites it (each has its own row) and only
// fills a stream the file leaves untagged.
const (
	Manual   = "manual"
	Detected = "detected"
)

// Statement is one row: a track's language from one source.
type Statement struct {
	Source, Lang, Layout string
	At                   time.Time
}

// Set is a file's statements by stream index, a manual one first.
type Set map[int][]Statement

// Querier is a *sql.DB or a *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Execer is a *sql.DB or a *sql.Tx.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Put stores st as the language of the file's stream index from st.Source,
// replacing what that source said before. The caller lays it over the stored
// probe (Overlay).
func Put(ctx context.Context, x Execer, fileID int64, index int, st Statement) error {
	_, err := x.ExecContext(ctx, `INSERT INTO audio_lang(file_id, stream_index, source, lang, layout, set_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(file_id, stream_index, source) DO UPDATE SET lang=excluded.lang, layout=excluded.layout, set_at=excluded.set_at`,
		fileID, index, st.Source, st.Lang, st.Layout, st.At.UTC().Format(time.RFC3339))
	return err
}

// ClearManual takes back the admin's word on a stream: what was detected, else
// the file's own tag, is what it has then.
func ClearManual(ctx context.Context, x Execer, fileID int64, index int) error {
	_, err := x.ExecContext(ctx, `DELETE FROM audio_lang WHERE file_id=? AND stream_index=? AND source=?`, fileID, index, Manual)
	return err
}

// Load reads a file's statements.
func Load(ctx context.Context, q Querier, fileID int64) (Set, error) {
	rows, err := q.QueryContext(ctx, `SELECT stream_index, source, lang, layout, set_at FROM audio_lang
		WHERE file_id=? ORDER BY stream_index, source DESC`, fileID) // 'manual' before 'detected'
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := Set{}
	for rows.Next() {
		var i int
		var s Statement
		var at string
		if err := rows.Scan(&i, &s.Source, &s.Lang, &s.Layout, &at); err != nil {
			return nil, err
		}
		s.At, _ = time.Parse(time.RFC3339, at)
		out[i] = append(out[i], s)
	}
	return out, rows.Err()
}

// Untagged reports whether a stream's tag names no language.
func Untagged(tag string) bool {
	t := strings.ToLower(strings.TrimSpace(tag))
	return t == "" || t == "und"
}

// Apply lays s over p: a track with a statement made for this layout takes
// its language, keeping the file's own in FileLang; every other track has
// the file's own, whatever was laid over it before. It reports whether p
// changed.
func (s Set) Apply(p *media.ProbeResult) bool {
	if len(p.Audio) == 0 {
		return false
	}
	layout := ""
	if len(s) > 0 {
		layout = Layout(p.Audio)
	}
	changed := false
	for i := range p.Audio {
		a := &p.Audio[i]
		was := *a
		if a.Stated {
			a.Lang, a.FileLang, a.Stated = a.FileLang, "", false
		}
		for _, st := range s[a.Index] {
			if st.Layout != layout || st.Source == Detected && !Untagged(a.Lang) {
				continue
			}
			a.FileLang, a.Lang, a.Stated = a.Lang, st.Lang, true
			break
		}
		changed = changed || *a != was
	}
	return changed
}

// Overlay is probeJSON, a file's probe, with the file's statements laid over
// it; the string itself when they change nothing.
func Overlay(ctx context.Context, q Querier, fileID int64, probeJSON string) (string, error) {
	if probeJSON == "" {
		return "", nil
	}
	set, err := Load(ctx, q, fileID)
	if err != nil {
		return "", err
	}
	if len(set) == 0 && !strings.Contains(probeJSON, `"Stated"`) {
		return probeJSON, nil
	}
	var p media.ProbeResult
	if json.Unmarshal([]byte(probeJSON), &p) != nil || !set.Apply(&p) {
		return probeJSON, nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
