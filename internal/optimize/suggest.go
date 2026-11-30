package optimize

import (
	"context"
	"sort"
)

// Suggestion is a library file the optimizer's rules would take now, with
// what it is and what it would become. Bitrate is the picture's (video) or
// the sound's (audio) in bit/s as the cached probe has it, 0 when unknown;
// OutBitrate the video's bit rate after, 0 for music. Quality is the
// preset: the video quality (high, balanced, compact) or the MP3 choice.
type Suggestion struct {
	FileID     int64  `json:"fileId"`
	Title      string `json:"title"`
	Show       string `json:"show"`
	Season     int    `json:"season"`
	Episode    int    `json:"episode"`
	Kind       string `json:"kind"`
	Size       int64  `json:"size"`
	DurationMs int64  `json:"durationMs"`
	Codec      string `json:"codec"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Bitrate    int64  `json:"bitrate"`
	OutHeight  int    `json:"outHeight"`
	OutBitrate int64  `json:"outBitrate"`
	Quality    string `json:"quality"`
	EstBytes   int64  `json:"estBytes"`
}

// Suggestions is the library as the optimizer's rules see it now. Files are
// the ones a library pass would take, the biggest saving first; Skipped
// counts the others by reason (the codes of optimize.skip.<code>), the
// kinds with no rule on aside. VideoRule and MusicRule say which rules are
// on. With the video rule off nothing would be taken, so Preview says the
// files are what re-encoding to HEVC under the settings' resolution and
// quality would take: the list is an offer, queued by hand.
type Suggestions struct {
	Files     []Suggestion   `json:"files"`
	Skipped   map[string]int `json:"skipped"`
	Bytes     int64          `json:"bytes"`
	EstBytes  int64          `json:"estBytes"`
	VideoRule bool           `json:"videoRule"`
	MusicRule bool           `json:"musicRule"`
	Preview   bool           `json:"preview"`
	// VideoParams is the choice a video of the list is encoded with: the
	// video rule's, and in a preview the rule as it would have to be to
	// take them (HEVC on). A caller that queues files of a preview names it.
	VideoParams  Params `json:"videoParams"`
	MinSavingPct int    `json:"minSavingPct"`
}

// attemptReason says whether code is one a skip row can hold that is no
// verdict of Decide: the file was reverted, cancelled or failed. Somebody has been
// through it, so it is not offered again until it or the rule changes.
func attemptReason(code string) bool {
	switch code {
	case "no_probe", "dolby_vision", "conforms", "interlaced", "not_worth", "cue_split", "not_lossless":
		return false
	}
	return code != ""
}

// skipQueued is counted for the files a job is already queued or running for.
const skipQueued = "queued"

// Suggest works out which files of the library the optimizer would take
// under the settings now, from the cached probes and the disk's sizes (no
// ffprobe). It is the library pass's own judgement (plan and Decide), so
// what is offered here is what the pass would queue, and not another copy
// of its rules.
func (s *Service) Suggest(ctx context.Context) (Suggestions, error) {
	st, err := Load(ctx, s.DB)
	if err != nil {
		return Suggestions{}, err
	}
	out := Suggestions{Files: []Suggestion{}, VideoRule: ruleOn(st, "video"), MusicRule: ruleOn(st, "audio"),
		VideoParams: ParamsFor(st, "video"), MinSavingPct: st.MinSavingPct}
	var p *Params
	if !out.VideoRule {
		out.Preview = true
		p = &Params{Kind: "video", MaxHeight: st.Video.MaxHeight, HEVC: true, Quality: st.Video.Quality}
		out.VideoParams = *p
	}
	plans, counts, err := s.planWith(ctx, Scope{Library: true}, p, false, true)
	if err != nil {
		return Suggestions{}, err
	}
	// music with its rule off is not "left out": there is nothing to count
	delete(counts, skipRuleOff)
	tried, err := s.Store.Skipped(ctx)
	if err != nil {
		return Suggestions{}, err
	}
	busy, err := s.Store.InState(ctx, StateQueued, StateRunning, StateSwapping)
	if err != nil {
		return Suggestions{}, err
	}
	inQueue := make(map[int64]bool, len(busy))
	for _, j := range busy {
		inQueue[j.FileID] = true
	}
	var reasons map[int64]string
	for _, pl := range plans {
		if !pl.dec.Do {
			continue
		}
		if inQueue[pl.FileID] {
			counts[skipQueued]++
			continue
		}
		if tried[pl.FileID] == pl.stamp {
			if reasons == nil {
				if reasons, err = s.Store.SkipReasons(ctx); err != nil {
					return Suggestions{}, err
				}
			}
			if attemptReason(reasons[pl.FileID]) {
				counts["tried"]++
				continue
			}
		}
		out.Files = append(out.Files, suggestionOf(pl))
		out.Bytes += pl.Size
		out.EstBytes += pl.dec.EstBytes
	}
	out.Skipped = counts
	sort.SliceStable(out.Files, func(i, j int) bool {
		a, b := out.Files[i], out.Files[j]
		if sa, sb := a.Size-a.EstBytes, b.Size-b.EstBytes; sa != sb {
			return sa > sb
		}
		return a.FileID < b.FileID
	})
	if err := s.nameEpisodes(ctx, out.Files); err != nil {
		return Suggestions{}, err
	}
	return out, nil
}

func suggestionOf(pl planned) Suggestion {
	sg := Suggestion{FileID: pl.FileID, Title: pl.Title, Kind: pl.Kind, Size: pl.Size, DurationMs: pl.Probe.DurationMs,
		EstBytes: pl.dec.EstBytes, OutHeight: pl.dec.OutHeight, OutBitrate: pl.dec.VideoBitrate}
	if v := pl.Probe.Video; pl.Kind == "video" && v != nil {
		sg.Codec, sg.Width, sg.Height, sg.Bitrate = v.Codec, v.Width, v.Height, v.BitRate
		sg.Quality = pl.params.Quality
	}
	if pl.Kind == "audio" && len(pl.Probe.Audio) > 0 {
		sg.Codec, sg.Bitrate = pl.Probe.Audio[0].Codec, pl.Probe.Audio[0].BitRate
		sg.Quality = pl.params.MP3
	}
	return sg
}

// nameEpisodes fills in the show and the numbers of the files whose item is
// an episode: a title alone ("The Hive") says little in a list of the
// library's files. One query for all of them.
func (s *Service) nameEpisodes(ctx context.Context, files []Suggestion) error {
	if len(files) == 0 {
		return nil
	}
	ids := make([]int64, len(files))
	at := make(map[int64]int, len(files))
	for i, f := range files {
		ids[i] = f.FileID
		at[f.FileID] = i
	}
	rows, err := s.DB.QueryContext(ctx, `WITH RECURSIVE up(fid, pid, title, depth) AS (
		SELECT f.id, i.parent_id, i.title, 0 FROM files f JOIN items i ON i.id = f.item_id
			WHERE f.id IN (SELECT value FROM json_each(?))
		UNION ALL SELECT up.fid, p.parent_id, p.title, up.depth + 1 FROM up JOIN items p ON p.id = up.pid)
		SELECT up.fid, up.title, COALESCE(i.season_no, 0), COALESCE(i.episode_no, 0)
		FROM up JOIN files f ON f.id = up.fid JOIN items i ON i.id = f.item_id
		WHERE up.pid IS NULL AND up.depth > 0`, jsonIDs(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var fid int64
		var show string
		var season, episode int
		if err := rows.Scan(&fid, &show, &season, &episode); err != nil {
			return err
		}
		f := &files[at[fid]]
		f.Show, f.Season, f.Episode = show, season, episode
	}
	return rows.Err()
}
