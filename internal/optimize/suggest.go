package optimize

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// Suggestion is a library file the optimizer's rules would take now, with
// what it is and what it would become. Bitrate is the picture's (video) or
// the sound's (audio) in bit/s as the cached probe has it, 0 when unknown;
// OutBitrate the video's bit rate after, always 0 now: the picture is
// encoded at a quality the probes choose, whose rate is not known before
// (the web leaves the rate out then). Quality is the
// preset: the video quality (high, balanced, compact) or the MP3 choice.
// AudioOnly: only the heavy audio of the video changes («тяжёлый звук»),
// the picture is copied (offered when it saves slimWorthBytes or the
// minimum share); AudioSaving is what the audio rule saves of the
// file (all of the saving of an audio-only one).
type Suggestion struct {
	FileID      int64  `json:"fileId"`
	Title       string `json:"title"`
	Show        string `json:"show"`
	Season      int    `json:"season"`
	Episode     int    `json:"episode"`
	Kind        string `json:"kind"`
	Size        int64  `json:"size"`
	DurationMs  int64  `json:"durationMs"`
	Codec       string `json:"codec"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Bitrate     int64  `json:"bitrate"`
	OutHeight   int    `json:"outHeight"`
	OutBitrate  int64  `json:"outBitrate"`
	Quality     string `json:"quality"`
	EstBytes    int64  `json:"estBytes"`
	AudioOnly   bool   `json:"audioOnly,omitempty"`
	AudioSaving int64  `json:"audioSaving,omitempty"`
}

// Suggestions is the library as the optimizer's rules see it now. Files are
// the ones a library pass would take, the biggest saving first; Skipped
// counts the others by reason (the codes of optimize.skip.<code>), the
// kinds with no rule on aside. VideoRule and MusicRule say which rules are
// on. With the video rule off nothing would be taken, so Preview says the
// files are what re-encoding to HEVC under the settings' resolution and
// quality would take: the list is an offer, queued by hand.
type Suggestions struct {
	Files   []Suggestion   `json:"files"`
	Skipped map[string]int `json:"skipped"`
	// SkippedBytes is the size of the files Skipped counts, by reason: as
	// the disk has it, or the last scan for a file it was not asked about.
	SkippedBytes map[string]int64 `json:"skippedBytes"`
	Bytes        int64            `json:"bytes"`
	EstBytes     int64            `json:"estBytes"`
	VideoRule    bool             `json:"videoRule"`
	MusicRule    bool             `json:"musicRule"`
	Preview      bool             `json:"preview"`
	// Next is when the optimizer may work next; nil while it may now, and
	// when it has nothing it would do by itself (NextRun).
	Next *NextRun `json:"next,omitempty"`
	// VideoParams is the choice a video of the list is encoded with: the
	// video rule's, and in a preview the rule as it would have to be to
	// take them (HEVC on). A caller that queues files of a preview names it.
	VideoParams  Params `json:"videoParams"`
	MinSavingPct int    `json:"minSavingPct"`
}

// attemptReason says whether code is one a skip row can hold that is no
// verdict of Decide: the file was reverted, cancelled or failed (the job's
// reason, or "failed" in a row from before the reason was kept). Somebody has been
// through it, so it is not offered again until it or the rule changes.
func attemptReason(code string) bool {
	switch code {
	case "no_probe", "dolby_vision", "conforms", "interlaced", "not_worth", "cue_split", "not_lossless":
		return false
	}
	return code != ""
}

// freshInterlaced says whether a skip row's code is the worker's own
// verdict on a fresh probe: "interlaced" while the cached probe pr has no
// field order (a row made before it was recorded). Decide on that cache takes
// the file, so the row is the only one that knows; without this the file was
// offered, queued and skipped again and again.
func freshInterlaced(code string, pr media.ProbeResult) bool {
	return code == "interlaced" && pr.Video != nil && pr.Video.FieldOrder == ""
}

// skipQueued is counted for the files a job is already queued or running for,
// skipCompressed for those the rules need not take again because a job of the
// optimizer made them what they are.
const (
	skipQueued     = "queued"
	skipCompressed = "compressed"
)

// NextRun is when the window opens, as heavy.State says it: At is "HH:MM" in
// the server's time, Day its weekday (0 is Sunday) when that is over a day
// away.
type NextRun struct {
	At  string `json:"at"`
	Day *int   `json:"day,omitempty"`
}

// nextRun is when the settings' window opens next, for a library that is
// compressed by itself or has jobs waiting; nil while it is open.
func (s *Service) nextRun(st Settings, waiting bool) *NextRun {
	if s.Window == nil || !waiting && !(st.AutoLibrary && st.AnyRule()) {
		return nil
	}
	w, now := st.When.Window(s.Window()), s.now()
	if w.Open(now) {
		return nil
	}
	next := w.NextOpen(now)
	if next.IsZero() {
		return nil
	}
	out := &NextRun{At: next.Format("15:04")}
	if next.Sub(now) > 24*time.Hour {
		day := int(next.Weekday())
		out.Day = &day
	}
	return out
}

// SkippedFile is a library file the suggestions leave out, with why. Reason
// is the code the file is counted under in Suggestions.Skipped (the codes
// of optimize.skip.<code>); Detail, for a file that was tried before
// ("tried"), is how that ended: reverted, cancelled, failed, ... Codec,
// Width, Height and Bitrate are what the cached probe says, as in a
// Suggestion; Size is the file's on the disk (0 when it is not there).
type SkippedFile struct {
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
	Reason     string `json:"reason"`
	Detail     string `json:"detail,omitempty"`
	// Releasable: an addon keeps the file and can be asked to let it go
	// (ReleaseFiles). Forcible: a hand pick takes it (it was judged and
	// left alone before, or saves less than the threshold).
	Releasable bool `json:"releasable,omitempty"`
	Forcible   bool `json:"forcible,omitempty"`
}

// SkippedList is the files of Suggestions.Skipped that a request asked for,
// the biggest first. Files is cut to the limit; Total and Bytes are of all
// the files that match.
type SkippedList struct {
	Files []SkippedFile `json:"files"`
	Total int           `json:"total"`
	Bytes int64         `json:"bytes"`
}

// MaxSkippedList is the most files Skipped lists in one answer.
const MaxSkippedList = 500

// Suggest works out which files of the library the optimizer would take
// under the settings now, from the cached probes and the disk's sizes (no
// ffprobe). It is the library pass's own judgement (plan and Decide), so
// what is offered here is what the pass would queue, and not another copy
// of its rules.
func (s *Service) Suggest(ctx context.Context) (Suggestions, error) {
	out, _, err := s.suggest(ctx, nil)
	return out, err
}

// skippedKeep is how long Skipped keeps the result of a pass: opening the
// list of one group after another is one pass, not one for each.
const skippedKeep = time.Minute

// Skipped lists the files Suggest leaves out under the reasons (the keys of
// Suggestions.Skipped; none: any), the biggest first and at most limit of
// them (0 or more than MaxSkippedList: MaxSkippedList). It is Suggest's own
// pass: the reason of a file is the one it is counted under there. The pass
// is a full library pass that looks at the disk for the files the database
// knows nothing of, so one runs at a time, and its result is kept for a
// minute: a caller that comes while it runs, or soon after, takes that.
func (s *Service) Skipped(ctx context.Context, reasons []string, limit int) (SkippedList, error) {
	if limit <= 0 || limit > MaxSkippedList {
		limit = MaxSkippedList
	}
	all, err := s.skippedFiles(ctx)
	if err != nil {
		return SkippedList{}, err
	}
	var files []SkippedFile
	for _, f := range all {
		if len(reasons) == 0 || slices.Contains(reasons, f.Reason) {
			files = append(files, f)
		}
	}
	out := SkippedList{Files: []SkippedFile{}, Total: len(files)}
	for _, f := range files {
		out.Bytes += f.Size
	}
	// the kept list is shared: the page is a copy, named in place
	page := slices.Clone(files[:min(len(files), limit)])
	if err := s.nameSkipped(ctx, page); err != nil {
		return SkippedList{}, err
	}
	if err := s.markSkipped(ctx, page); err != nil {
		return SkippedList{}, err
	}
	out.Files = append(out.Files, page...)
	return out, nil
}

// skippedFiles is every file Suggest leaves out, the biggest first: one
// pass at a time, kept for skippedKeep unless a job was queued, cancelled or
// reverted since it began.
func (s *Service) skippedFiles(ctx context.Context) ([]SkippedFile, error) {
	s.skippedMu.Lock()
	defer s.skippedMu.Unlock()
	now := s.now()
	if gen := s.skippedGen.Load(); s.skippedAll != nil && s.skippedMade == gen && !s.skippedAt.After(now) && now.Sub(s.skippedAt) < skippedKeep {
		return s.skippedAll, nil
	}
	gen := s.skippedGen.Load()
	_, files, err := s.suggest(ctx, func(string) bool { return true })
	if err != nil {
		return nil, err
	}
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].Size != files[j].Size {
			return files[i].Size > files[j].Size
		}
		return files[i].FileID < files[j].FileID
	})
	if files == nil {
		files = []SkippedFile{}
	}
	s.skippedAll, s.skippedAt, s.skippedMade = files, now, gen
	return files, nil
}

// forgetSkipped drops the kept result of Skipped (a pass that is running
// now is not kept either): the queue changed under it.
func (s *Service) forgetSkipped() { s.skippedGen.Add(1) }

// suggest is Suggest, which also lists the files left out whose reason
// `list` accepts (nil: none are listed).
func (s *Service) suggest(ctx context.Context, list func(reason string) bool) (Suggestions, []SkippedFile, error) {
	st, err := Load(ctx, s.DB)
	if err != nil {
		return Suggestions{}, nil, err
	}
	out := Suggestions{Files: []Suggestion{}, VideoRule: ruleOn(st, "video"), MusicRule: ruleOn(st, "audio"),
		VideoParams: ParamsFor(st, "video"), MinSavingPct: st.MinSavingPct}
	var p *Params
	if !out.VideoRule {
		out.Preview = true
		p = &Params{Kind: "video", MaxHeight: st.Video.MaxHeight, HEVC: true, Quality: st.Video.Quality}
		out.VideoParams = *p
	}
	plans, left, err := s.planLeft(ctx, Scope{Library: true}, p, false, true)
	if err != nil {
		return Suggestions{}, nil, err
	}
	tried, err := s.Store.Skipped(ctx)
	if err != nil {
		return Suggestions{}, nil, err
	}
	busy, err := s.Store.InState(ctx, StateQueued, StateRunning, StateSwapping)
	if err != nil {
		return Suggestions{}, nil, err
	}
	inQueue := make(map[int64]bool, len(busy))
	for _, j := range busy {
		inQueue[j.FileID] = true
	}
	ours, err := s.Store.CompressedFiles(ctx)
	if err != nil {
		return Suggestions{}, nil, err
	}
	counts, sizes := map[string]int{}, map[string]int64{}
	var skipped []SkippedFile
	leave := func(c Candidate, reason, detail string) {
		if ours[c.FileID] && (reason == "conforms" || reason == "not_lossless" || reason == "not_worth") {
			reason = skipCompressed
		}
		counts[reason]++
		if c.Size > 0 {
			sizes[reason] += c.Size
		} else {
			sizes[reason] += c.Stored
		}
		if list != nil && list(reason) && ctx.Err() == nil {
			// a file the database already objected to was not looked at on the
			// disk (a pass never touches it): a list of them is ordered by
			// size, so it is looked at here, and only here
			if c.Size == 0 {
				if fi, err := os.Stat(c.Path); err == nil && fi.Mode().IsRegular() {
					c.Size = fi.Size()
				}
			}
			skipped = append(skipped, skippedOf(c, reason, detail))
		}
	}
	for _, l := range left {
		// music with its rule off is not "left out": there is nothing to count
		if l.Reason != skipRuleOff {
			leave(l.Candidate, l.Reason, "")
		}
	}
	var reasons map[int64]string
	for _, pl := range plans {
		if !pl.dec.Do {
			leave(pl.Candidate, pl.dec.Skip, "")
			continue
		}
		if inQueue[pl.FileID] {
			leave(pl.Candidate, skipQueued, "")
			continue
		}
		if tried[pl.FileID] == pl.stamp {
			if reasons == nil {
				if reasons, err = s.Store.SkipReasons(ctx); err != nil {
					return Suggestions{}, nil, err
				}
			}
			if r := reasons[pl.FileID]; attemptReason(r) || freshInterlaced(r, pl.Probe) {
				leave(pl.Candidate, "tried", r)
				continue
			}
		}
		out.Files = append(out.Files, suggestionOf(pl))
		out.Bytes += pl.Size
		out.EstBytes += pl.dec.EstBytes
	}
	out.Skipped, out.SkippedBytes, out.Next = counts, sizes, s.nextRun(st, len(busy) > 0)
	if err := ctx.Err(); err != nil {
		return Suggestions{}, nil, err
	}
	if list != nil {
		return out, skipped, nil // the files left out were asked for, not the offer
	}
	sort.SliceStable(out.Files, func(i, j int) bool {
		a, b := out.Files[i], out.Files[j]
		if sa, sb := a.Size-a.EstBytes, b.Size-b.EstBytes; sa != sb {
			return sa > sb
		}
		return a.FileID < b.FileID
	})
	if err := s.nameEpisodes(ctx, out.Files); err != nil {
		return Suggestions{}, nil, err
	}
	return out, skipped, nil
}

// Describe says what the files of jobs are and what each job makes of them,
// as a suggestion does (by job id): from the cached probe and the job's own
// parameters, and the sizes the job was queued with. A job whose file has no
// usable probe any more is described by what is known of it.
func (s *Service) Describe(ctx context.Context, jobs []Job) (map[int64]Suggestion, error) {
	out := make(map[int64]Suggestion, len(jobs))
	if len(jobs) == 0 {
		return out, nil
	}
	ids := make([]int64, len(jobs))
	for i, j := range jobs {
		ids[i] = j.FileID
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, COALESCE(probe_json, '') FROM files WHERE id IN (SELECT value FROM json_each(?))`, jsonIDs(ids))
	if err != nil {
		return nil, err
	}
	probes := make(map[int64]media.ProbeResult, len(jobs))
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		var pr media.ProbeResult
		if raw != "" {
			_ = json.Unmarshal([]byte(raw), &pr) // an unreadable probe is as good as none
		}
		probes[id] = pr
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	names, err := s.EpisodeNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	shares := s.priorShares(ctx)
	for _, j := range jobs {
		c := Candidate{FileID: j.FileID, Path: j.SrcPath, Title: j.Title, Kind: j.Params.Kind, Size: j.SizeBefore, Probe: probes[j.FileID]}
		d := Decide(Input{Probe: c.Probe, Path: c.Path, Size: c.Size, Shares: shares}, j.Params, 0, true)
		sg := suggestionOf(planned{Candidate: c, params: j.Params, dec: d})
		if j.EstAfter > 0 {
			sg.EstBytes = j.EstAfter
		}
		if e, ok := names[j.FileID]; ok {
			sg.Show, sg.Season, sg.Episode = e.Show, e.Season, e.Episode
		}
		out[j.ID] = sg
	}
	return out, nil
}

// facts is what the cached probe says of a file the way a list shows it: the
// codec, the picture's size and the bit rate of the picture (video) or of
// the sound (audio).
func facts(c Candidate) (codec string, width, height int, bitrate int64) {
	if v := c.Probe.Video; c.Kind == "video" && v != nil {
		codec, width, height, bitrate = v.Codec, v.Width, v.Height, v.BitRate
	}
	if c.Kind == "audio" && len(c.Probe.Audio) > 0 {
		codec, bitrate = c.Probe.Audio[0].Codec, c.Probe.Audio[0].BitRate
	}
	return
}

func skippedOf(c Candidate, reason, detail string) SkippedFile {
	f := SkippedFile{FileID: c.FileID, Title: c.Title, Kind: c.Kind, Size: c.Size, DurationMs: c.Probe.DurationMs, Reason: reason, Detail: detail}
	f.Codec, f.Width, f.Height, f.Bitrate = facts(c)
	return f
}

func suggestionOf(pl planned) Suggestion {
	sg := Suggestion{FileID: pl.FileID, Title: pl.Title, Kind: pl.Kind, Size: pl.Size, DurationMs: pl.Probe.DurationMs,
		EstBytes: pl.dec.EstBytes, OutHeight: pl.dec.OutHeight,
		AudioOnly: pl.dec.AudioOnly, AudioSaving: pl.dec.AudioSaving}
	sg.Codec, sg.Width, sg.Height, sg.Bitrate = facts(pl.Candidate)
	switch pl.Kind {
	case "video":
		if pl.Probe.Video != nil && !pl.dec.AudioOnly {
			sg.Quality = pl.params.Quality
		}
	case "audio":
		if len(pl.Probe.Audio) > 0 {
			sg.Quality = pl.params.MP3
		}
	}
	return sg
}

// EpisodeName is the show, season and episode number of a file whose item
// is an episode.
type EpisodeName struct {
	Show            string
	Season, Episode int
}

// EpisodeNames finds the show and the numbers of the files whose item is an
// episode, by file id: a title alone ("The Hive") says little in a list of
// the library's files. One query for all of them.
func (s *Service) EpisodeNames(ctx context.Context, ids []int64) (map[int64]EpisodeName, error) {
	out := map[int64]EpisodeName{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.DB.QueryContext(ctx, `WITH RECURSIVE up(fid, pid, title, depth) AS (
		SELECT f.id, i.parent_id, i.title, 0 FROM files f JOIN items i ON i.id = f.item_id
			WHERE f.id IN (SELECT value FROM json_each(?))
		UNION ALL SELECT up.fid, p.parent_id, p.title, up.depth + 1 FROM up JOIN items p ON p.id = up.pid)
		SELECT up.fid, up.title, COALESCE(i.season_no, 0), COALESCE(i.episode_no, 0)
		FROM up JOIN files f ON f.id = up.fid JOIN items i ON i.id = f.item_id
		WHERE up.pid IS NULL AND up.depth > 0`, jsonIDs(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var fid int64
		var e EpisodeName
		if err := rows.Scan(&fid, &e.Show, &e.Season, &e.Episode); err != nil {
			return nil, err
		}
		out[fid] = e
	}
	return out, rows.Err()
}

// nameEpisodes fills in the show and the numbers of the suggested files whose
// item is an episode.
func (s *Service) nameEpisodes(ctx context.Context, files []Suggestion) error {
	ids := make([]int64, len(files))
	for i, f := range files {
		ids[i] = f.FileID
	}
	names, err := s.EpisodeNames(ctx, ids)
	if err != nil {
		return err
	}
	for i := range files {
		if e, ok := names[files[i].FileID]; ok {
			files[i].Show, files[i].Season, files[i].Episode = e.Show, e.Season, e.Episode
		}
	}
	return nil
}

// nameSkipped is nameEpisodes for the files left out.
func (s *Service) nameSkipped(ctx context.Context, files []SkippedFile) error {
	ids := make([]int64, len(files))
	for i, f := range files {
		ids[i] = f.FileID
	}
	names, err := s.EpisodeNames(ctx, ids)
	if err != nil {
		return err
	}
	for i := range files {
		if e, ok := names[files[i].FileID]; ok {
			files[i].Show, files[i].Season, files[i].Episode = e.Show, e.Season, e.Episode
		}
	}
	return nil
}
