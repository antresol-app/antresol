package voclean

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// The reasons a track is not cleaned, as «Неподходящие дорожки» groups
// them (the web's settings.voclean.reason.<code>). Measure.Why is free
// text made for the log; Reason reads it back into one of these.
const (
	ReasonLayoutsDiffer = "layouts_differ" // the voice-over and the original have different channel counts
	ReasonStereo        = "stereo"         // a stereo voice-over over a stereo original: waits for the ML step
	ReasonMono          = "mono"           // a mono voice-over: nothing to subtract
	ReasonLayout        = "layout"         // another layout than 5.1 or 7.1
	ReasonTooShort      = "too_short"      // the file is too short to measure
	ReasonSilent        = "silent"         // a measured window is silent
	ReasonAnotherCut    = "another_cut"    // the lag is beyond the limit: another cut
	ReasonNotLaidOver   = "not_laid_over"  // the fronts are not the original's: another mix under the voices
	ReasonNoVoices      = "no_voices"      // the centre is the original's: no voices laid over it
	ReasonDrifts        = "drifts"         // the lag varies over the file: another cut or frame rate
	ReasonNoDialogue    = "no_dialogue"    // no dialogue of the original to check the centre against
	ReasonDub           = "dub"            // the original's dialogue is not in the centre: a dub
	ReasonInterleaved   = "interleaved"    // the file's streams cannot be read in step
	ReasonOtherMaster   = "other_master"   // stereo: the soundtracks do not match
	ReasonMemory        = "memory"         // too little free memory for the speech model: tried again
	ReasonOther         = "other"          // a reason not known here (Detail says it)
	ReasonFailed        = "failed"         // the cleaning failed (Detail: the error)
)

var (
	atWindow    = regexp.MustCompile(`^at \d+%: `)
	channelsWhy = regexp.MustCompile(`^(\d+) channels: `)
)

// Reason is the code of a not-eligible track's Measure.Why.
func Reason(why string) string {
	why = strings.TrimPrefix(strings.TrimSpace(why), "voclean: ")
	why = atWindow.ReplaceAllString(why, "")
	switch {
	case why == "":
		return ReasonOther
	case strings.HasPrefix(why, "layouts differ"):
		return ReasonLayoutsDiffer
	case strings.HasPrefix(why, "stereo:"):
		return ReasonStereo
	case channelsWhy.MatchString(why):
		if n, _ := strconv.Atoi(channelsWhy.FindStringSubmatch(why)[1]); n == 1 {
			return ReasonMono
		}
		return ReasonLayout
	case strings.HasPrefix(why, "too short"):
		return ReasonTooShort
	case why == "silent":
		return ReasonSilent
	case strings.HasPrefix(why, "lag varies"):
		return ReasonDrifts
	case strings.HasPrefix(why, "lag ") && strings.Contains(why, "another cut"):
		return ReasonAnotherCut
	case strings.HasPrefix(why, "another master"):
		return ReasonOtherMaster
	case strings.HasPrefix(why, "front residual"):
		return ReasonNotLaidOver
	case strings.HasPrefix(why, "centre residual"):
		return ReasonNoVoices
	case strings.HasPrefix(why, "no dialogue"):
		return ReasonNoDialogue
	case strings.Contains(why, "a dub, not a voice-over"):
		return ReasonDub
	case strings.Contains(why, ErrBadlyInterleaved.Error()):
		return ReasonInterleaved
	}
	return ReasonOther
}

// NotCleaned is a track of «Неподходящие дорожки»: not eligible or failed.
// Title, Show, Season, Episode: the film, or the episode and its show.
// Lang, TrackTitle, Studio, Codec, Channels: the voice-over (Codec and
// Channels as the file's probe has them; unknown for an external one,
// External its file). OrigLang, OrigChannels: the original it was
// measured against. Detail: why in the measure's words, or the failure's
// error ("" when it was not kept). Fails, RetryAt: a failed track's tries
// and its next one ("" when given up).
type NotCleaned struct {
	FileID       int64  `json:"fileId"`
	VoIndex      int    `json:"voIndex"`
	State        string `json:"state"`
	Reason       string `json:"reason"`
	Detail       string `json:"detail,omitempty"`
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	Show         string `json:"show,omitempty"`
	Season       int    `json:"season,omitempty"`
	Episode      int    `json:"episode,omitempty"`
	Path         string `json:"path"`
	Lang         string `json:"lang"`
	TrackTitle   string `json:"trackTitle"`
	Studio       string `json:"studio"`
	Codec        string `json:"codec"`
	Channels     int    `json:"channels"`
	External     string `json:"external,omitempty"`
	OrigLang     string `json:"origLang"`
	OrigChannels int    `json:"origChannels"`
	Fails        int    `json:"fails"`
	RetryAt      string `json:"retryAt,omitempty"`
	// Audio: every audio track of the file, on a no_language entry and on
	// one of Stated (what «Указать язык» shows).
	Audio []AudioTrack `json:"audio,omitempty"`
	// Undetected, on a no_language entry: the language model listened to the
	// file and could not tell.
	Undetected bool `json:"undetected,omitempty"`
	// Layout names the audio layout Audio is of (SetLanguages' token).
	Layout string `json:"layout,omitempty"`
}

// ListLimit is how many files NotCleaned and Stated name of those that wait
// for a language or have one set, when the caller says no other.
const ListLimit = 200

// NotCleaned lists the tracks Status counts as failed or not eligible, and
// the files that wait for a language (ReasonNoLanguage, one entry a file, the
// newest limit of them; more is how many are left out): the failed first,
// then by title and track.
func (w *Worker) NotCleaned(ctx context.Context, limit int) (list []NotCleaned, more int, err error) {
	if w.DB == nil {
		return nil, 0, nil
	}
	rows, err := w.DB.QueryContext(ctx, `SELECT c.file_id, c.vo_index, c.orig_index, c.state, c.studio, c.lang, c.title,
		  c.measure_json, c.error, c.fails, COALESCE(c.retry_at,''), c.vo_path, f.path, COALESCE(f.probe_json,''),
		  i.kind, i.title, COALESCE(i.season_no,0), COALESCE(i.episode_no,0), i.parent_id
		FROM cleaned_audio c JOIN files f ON f.id=c.file_id JOIN items i ON i.id=f.item_id
		WHERE c.state IN ('failed','not_eligible')`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []NotCleaned{}
	var parents []*int64 // of each entry of out
	probes := map[string]media.ProbeResult{}
	for rows.Next() {
		var n NotCleaned
		var orig int
		var measure, errText, probeJSON string
		var parent *int64
		if err := rows.Scan(&n.FileID, &n.VoIndex, &orig, &n.State, &n.Studio, &n.Lang, &n.TrackTitle,
			&measure, &errText, &n.Fails, &n.RetryAt, &n.External, &n.Path, &probeJSON,
			&n.Kind, &n.Title, &n.Season, &n.Episode, &parent); err != nil {
			return nil, 0, err
		}
		if n.State == "failed" {
			n.Reason, n.Detail = ReasonFailed, errText
			if strings.HasPrefix(errText, ErrNoMemory.Error()) {
				n.Reason = ReasonMemory
			}
		} else {
			var m Measure
			_ = json.Unmarshal([]byte(measure), &m)
			n.Reason, n.Detail = Reason(m.Why), m.Why
		}
		p, ok := probes[probeJSON]
		if !ok {
			_ = json.Unmarshal([]byte(probeJSON), &p)
			probes[probeJSON] = p
		}
		for _, a := range p.Audio {
			if a.Index == n.VoIndex && n.External == "" {
				n.Codec, n.Channels = a.Codec, a.Channels
			}
			if a.Index == orig {
				n.OrigLang, n.OrigChannels = a.Lang, a.Channels
			}
		}
		out, parents = append(out, n), append(parents, parent)
	}
	if err := rows.Close(); err != nil {
		return nil, 0, err
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	unknown, unknownParents, more, err := w.noLanguage(ctx, limit)
	if err != nil {
		return nil, 0, err
	}
	out, parents = append(out, unknown...), append(parents, unknownParents...)
	if err := w.showTitles(ctx, out, parents); err != nil {
		return nil, 0, err
	}
	sortNotCleaned(out)
	return out, more, nil
}

// showTitles names the show of each entry that has a parent.
func (w *Worker) showTitles(ctx context.Context, list []NotCleaned, parents []*int64) error {
	titles := map[int64]string{}
	for i, pid := range parents {
		if pid == nil {
			continue
		}
		show, ok := titles[*pid]
		if !ok {
			var err error
			if show, err = w.rootTitle(ctx, *pid); err != nil {
				return err
			}
			titles[*pid] = show
		}
		list[i].Show = show
	}
	return nil
}

func sortNotCleaned(out []NotCleaned) {
	sort.SliceStable(out, func(a, b int) bool {
		x, y := out[a], out[b]
		if (x.State == "failed") != (y.State == "failed") {
			return x.State == "failed"
		}
		if nx, ny := strings.ToLower(nameOf(x)), strings.ToLower(nameOf(y)); nx != ny {
			return nx < ny
		}
		if x.Season != y.Season {
			return x.Season < y.Season
		}
		if x.Episode != y.Episode {
			return x.Episode < y.Episode
		}
		if tx, ty := strings.ToLower(x.Title), strings.ToLower(y.Title); tx != ty {
			return tx < ty
		}
		if x.FileID != y.FileID {
			return x.FileID < y.FileID
		}
		return x.VoIndex < y.VoIndex
	})
}

// nameOf is what a track sorts under: its show, or its own title.
func nameOf(n NotCleaned) string {
	if n.Show != "" {
		return n.Show
	}
	return n.Title
}

// rootTitle is the title of the topmost item above id (an episode's show,
// over its season), id's own when it has no parent.
func (w *Worker) rootTitle(ctx context.Context, id int64) (string, error) {
	var title string
	err := w.DB.QueryRowContext(ctx, `WITH RECURSIVE up(id, pid, title, depth) AS (
		  SELECT id, parent_id, title, 0 FROM items WHERE id=?
		  UNION ALL SELECT p.id, p.parent_id, p.title, up.depth+1 FROM up JOIN items p ON p.id=up.pid WHERE up.depth < 8)
		SELECT title FROM up ORDER BY depth DESC LIMIT 1`, id).Scan(&title)
	return title, err
}

// Retry is «Повторить» on a failed track: queued again with its failures
// forgotten, and a pass asked for. False when the track is not failed (it
// went on meanwhile, or there is none).
func (w *Worker) Retry(ctx context.Context, fileID int64, voIndex int) (bool, error) {
	n, err := w.requeueFailed(ctx, ` AND file_id=? AND vo_index=?`, fileID, voIndex)
	return n > 0, err
}

// RetryFailed is «Повторить все неудавшиеся»: every failed track queued
// again, the ones waiting for their retry and the given-up ones alike. It
// returns how many.
func (w *Worker) RetryFailed(ctx context.Context) (int, error) {
	return w.requeueFailed(ctx, ``)
}

func (w *Worker) requeueFailed(ctx context.Context, where string, args ...any) (int, error) {
	if w.DB == nil {
		return 0, nil
	}
	now := w.now().UTC().Format(time.RFC3339)
	// the ones due already are in the queue's count
	var waiting int64
	if err := w.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM cleaned_audio WHERE state='failed' AND (retry_at IS NULL OR retry_at>?)`+where,
		append([]any{now}, args...)...).Scan(&waiting); err != nil {
		return 0, err
	}
	res, err := w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET state='queued', measure_json='', path='', fails=0, retry_at=NULL, error='', updated_at=?
		WHERE state='failed'`+where, append([]any{w.stamp()}, args...)...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n > 0 {
		if w.dueKnown.Load() {
			w.due.Add(min(waiting, n))
		}
		w.Kick()
	}
	return int(n), nil
}
