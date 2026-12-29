package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/optimize"
	"github.com/go-chi/chi/v5"
)

// optimizeAPI is «Настройки сервера → Оптимизация медиатеки» (admin): the
// optimizer's settings, what a request would save, the jobs and the undo.
type optimizeAPI struct {
	svc   *optimize.Service
	accel *media.Accel // nil: the CPU encoder is reported
}

func mountOptimize(r chi.Router, deps Deps) {
	if deps.Optimize == nil || deps.DB == nil {
		return
	}
	o := &optimizeAPI{svc: deps.Optimize, accel: deps.Accel}
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAdmin)
		r.Get("/api/settings/optimize", o.getSettings)
		r.Put("/api/settings/optimize", o.putSettings)
		r.Post("/api/admin/optimize/estimate", o.estimate)
		r.Get("/api/admin/optimize/suggestions", o.suggestions)
		r.Get("/api/admin/optimize/skipped", o.skipped)
		r.Get("/api/admin/optimize/savings", o.savings)
		r.Post("/api/admin/optimize/jobs", o.enqueue)
		r.Post("/api/admin/optimize/release", o.release)
		r.Get("/api/admin/optimize/jobs", o.list)
		r.Post("/api/admin/optimize/jobs/{id}/revert", o.revert)
		r.Post("/api/admin/optimize/jobs/{id}/cancel", o.cancel)
		r.Post("/api/admin/optimize/jobs/{id}/retry", o.retry)
		r.Post("/api/admin/optimize/originals/delete", o.deleteOriginals)
	})
}

// optimizeTotals is optimize.Totals as the web app reads it.
type optimizeTotals struct {
	Freed            int64      `json:"freed"`
	PendingOriginals int64      `json:"pendingOriginals"`
	PendingSaving    int64      `json:"pendingSaving"`
	NextPurge        *time.Time `json:"nextPurge"`
	Queued           int        `json:"queued"`
}

func (o *optimizeAPI) totals(r *http.Request) (optimizeTotals, error) {
	t, err := o.svc.Store.Totals(r.Context())
	return optimizeTotals{Freed: t.Freed, PendingOriginals: t.PendingOriginals, PendingSaving: t.PendingSaving, NextPurge: t.NextPurge, Queued: t.Queued}, err
}

// encoder names what a re-encode runs on now: qsv, vaapi, or software (the
// CPU, when no GPU has a working HEVC encoder).
func (o *optimizeAPI) encoder() string {
	if o.accel == nil {
		return "software"
	}
	switch m := o.accel.OptimizeEncoder().Mode; m {
	case media.HWQSV, media.HWVAAPI:
		return m
	}
	return "software"
}

// optimizeSettingsView is GET /api/settings/optimize. TimeZone and UTCOffset
// say which zone the server's times of day are in: the process's. TimeZone
// is its IANA name, empty when the process does not know one (a container
// with no TZ and no zoneinfo link); UTCOffset is always there.
type optimizeSettingsView struct {
	Settings  optimize.Settings `json:"settings"`
	Encoder   string            `json:"encoder"`
	TimeZone  string            `json:"timeZone"`
	UTCOffset string            `json:"utcOffset"`
	Totals    optimizeTotals    `json:"totals"`
}

// serverZone names the zone of loc: the IANA name when it is known (the
// location's own, which Go takes from TZ or /etc/localtime, else the TZ
// variable) and the offset from UTC at now, as "UTC+1" or "UTC+5:30". The
// zone abbreviation is no help: it is "+03" for many zones, "IST" for three,
// and "UTC" when a container has no zoneinfo.
func serverZone(loc *time.Location, tzEnv string, now time.Time) (name, offset string) {
	name = loc.String()
	if name == "Local" || name == "" {
		name = strings.TrimPrefix(tzEnv, ":")
		if _, err := time.LoadLocation(name); err != nil || name == "Local" {
			name = ""
		}
	}
	_, secs := now.In(loc).Zone()
	sign := "+"
	if secs < 0 {
		sign, secs = "-", -secs
	}
	offset = fmt.Sprintf("UTC%s%d", sign, secs/3600)
	if m := secs % 3600 / 60; m != 0 {
		offset += fmt.Sprintf(":%02d", m)
	}
	return name, offset
}

func (o *optimizeAPI) getSettings(w http.ResponseWriter, r *http.Request) {
	s, err := optimize.Load(r.Context(), o.svc.DB)
	if err != nil {
		internalErr(w, r, "optimize settings", err)
		return
	}
	t, err := o.totals(r)
	if err != nil {
		internalErr(w, r, "optimize totals", err)
		return
	}
	zone, offset := serverZone(time.Local, os.Getenv("TZ"), time.Now())
	writeJSON(w, http.StatusOK, optimizeSettingsView{Settings: s, Encoder: o.encoder(), TimeZone: zone, UTCOffset: offset, Totals: t})
}

// putSettings stores the settings: a field the body lacks stays as it was.
// The watermark is the server's (Save ignores the body's), as is the
// deprecated schedule, and the worker is woken: a rule may just have given
// it work.
func (o *optimizeAPI) putSettings(w http.ResponseWriter, r *http.Request) {
	in, err := optimize.Load(r.Context(), o.svc.DB)
	if err != nil {
		internalErr(w, r, "optimize settings", err)
		return
	}
	if !decode(w, r, &in) {
		return
	}
	if err := in.Validate(); err != nil {
		writeErr(w, r, http.StatusBadRequest, err.Error())
		return
	}
	saved, err := optimize.Save(r.Context(), o.svc.DB, in)
	if err != nil {
		internalErr(w, r, "optimize settings", err)
		return
	}
	if o.svc.Kick != nil {
		o.svc.Kick()
	}
	writeJSON(w, http.StatusOK, saved)
}

// optimizeRequest is the body of the estimate and of queueing jobs. Params
// is the choice made in the dialog for its kind of file; without it the
// settings' rules apply.
type optimizeRequest struct {
	Scope  optimize.Scope   `json:"scope"`
	Params *optimize.Params `json:"params"`
	Now    bool             `json:"now"`
}

// checkParams: p, if given, is a choice the worker understands. The checks
// are Settings.Validate's, run on the rule the params would be.
func checkParams(p *optimize.Params) error {
	if p == nil {
		return nil
	}
	s := optimize.Defaults()
	switch p.Kind {
	case "video":
		s.Video = optimize.VideoRule{MaxHeight: p.MaxHeight, HEVC: p.HEVC, Quality: p.Quality}
		switch {
		case p.AudioTracks == "":
		case p.AudioTracks == optimize.TracksRuOrig && p.SlimAudio:
			s.Audio.Tracks = p.AudioTracks
		default:
			return fmt.Errorf("params: audioTracks %q is not ru_orig with slimAudio", p.AudioTracks)
		}
	case "audio":
		if p.SlimAudio || p.AudioTracks != "" {
			return errors.New("params: the audio rule is a video's")
		}
		s.Music.MP3 = p.MP3
	default:
		return errors.New("params: kind is not video or audio")
	}
	return s.Validate()
}

// readRequest decodes and checks the body; false: the answer is written. A
// scope that is not the whole library is somebody's pick by hand, which the
// optimizer judges by looser rules.
func readRequest(w http.ResponseWriter, r *http.Request) (optimizeRequest, bool) {
	var in optimizeRequest
	if !decodeBody(w, r, &in, 1<<20, "", false) {
		return in, false
	}
	if err := checkParams(in.Params); err != nil {
		writeErr(w, r, http.StatusBadRequest, err.Error())
		return in, false
	}
	in.Scope.Manual = !in.Scope.Library
	return in, true
}

func (o *optimizeAPI) estimate(w http.ResponseWriter, r *http.Request) {
	in, ok := readRequest(w, r)
	if !ok {
		return
	}
	est, err := o.svc.Estimate(r.Context(), in.Scope, in.Params)
	if err != nil {
		internalErr(w, r, "optimize estimate", err)
		return
	}
	if est.Skipped == nil {
		est.Skipped = map[string]int{}
	}
	writeJSON(w, http.StatusOK, est)
}

// suggestions answers what the optimizer's rules would take from the library
// now (its files by saving, and the others counted by reason), from the
// cached probes: no ffprobe runs.
func (o *optimizeAPI) suggestions(w http.ResponseWriter, r *http.Request) {
	sg, err := o.svc.Suggest(r.Context())
	if err != nil {
		internalErr(w, r, "optimize suggestions", err)
		return
	}
	writeJSON(w, http.StatusOK, sg)
}

// savings answers what compression has given back: in all, and on each disk
// of the library's video and music folders, with how full the disk is, and
// what is still to come when the kept originals go. Read-only: it looks at
// the disks and sums the finished jobs.
func (o *optimizeAPI) savings(w http.ResponseWriter, r *http.Request) {
	sv, err := o.svc.Savings(r.Context())
	if err != nil {
		internalErr(w, r, "optimize savings", err)
		return
	}
	writeJSON(w, http.StatusOK, sv)
}

// skipped answers which files the suggestions leave out under the reasons of
// ?reasons=a,b (the keys of the suggestions' skipped counts; none: all of
// them), the biggest first, at most ?limit= (up to 500) of them, each with the
// reason it is counted under. The answer says how many match in all.
func (o *optimizeAPI) skipped(w http.ResponseWriter, r *http.Request) {
	var reasons []string
	for _, c := range strings.Split(r.URL.Query().Get("reasons"), ",") {
		if c = strings.TrimSpace(c); c != "" {
			reasons = append(reasons, c)
		}
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := o.svc.Skipped(r.Context(), reasons, limit)
	if err != nil {
		internalErr(w, r, "optimize skipped", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (o *optimizeAPI) enqueue(w http.ResponseWriter, r *http.Request) {
	in, ok := readRequest(w, r)
	if !ok {
		return
	}
	source := "manual"
	if in.Scope.Library {
		source = "pass"
	}
	n, err := o.svc.Enqueue(r.Context(), in.Scope, in.Params, source, in.Now)
	if err != nil {
		internalErr(w, r, "optimize enqueue", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"queued": n})
}

// maxReleaseFiles caps one «Отпустить»: the files of a group's list.
const maxReleaseFiles = 5000

// release is «Отпустить» of the files addons keep out of the optimizer's
// reach: {"fileIds": [...], "params": ...} → {"released", "queued",
// "refused": [{"fileId", "code", "error"}]}. The addons that keep the files
// are asked to let them go (files.release), and the files let go are queued
// as a hand pick with params (none: the settings').
func (o *optimizeAPI) release(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FileIDs []int64          `json:"fileIds"`
		Params  *optimize.Params `json:"params"`
	}
	if !decodeBody(w, r, &in, 1<<20, "", false) {
		return
	}
	if len(in.FileIDs) == 0 || len(in.FileIDs) > maxReleaseFiles {
		writeErr(w, r, http.StatusBadRequest, fmt.Sprintf("fileIds: 1 to %d files", maxReleaseFiles))
		return
	}
	if err := checkParams(in.Params); err != nil {
		writeErr(w, r, http.StatusBadRequest, err.Error())
		return
	}
	res, err := o.svc.ReleaseFiles(r.Context(), in.FileIDs, in.Params)
	if err != nil {
		internalErr(w, r, "optimize release", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// optimizeJobView is a job of GET /api/admin/optimize/jobs.
type optimizeJobView struct {
	ID     int64  `json:"id"`
	FileID int64  `json:"fileId"`
	Title  string `json:"title"`
	// Show, Season and Episode are an episode's (absent otherwise): its
	// title alone does not say which show it is from.
	Show       string `json:"show,omitempty"`
	Season     int    `json:"season,omitempty"`
	Episode    int    `json:"episode,omitempty"`
	Source     string `json:"source"`
	State      string `json:"state"`
	Reason     string `json:"reason"`
	SizeBefore int64  `json:"sizeBefore"`
	SizeAfter  int64  `json:"sizeAfter"`
	EstAfter   int64  `json:"estAfter"`
	// EstProbed: EstAfter is the job's own, not the prior a queued video
	// starts with (a rough share of the source, the same for every film):
	// its quality probes measured it, or it is past them (encode, verify),
	// or the file is music or only its audio changes, whose sizes follow
	// from the bit rates.
	EstProbed  bool       `json:"estProbed"`
	CreatedAt  time.Time  `json:"createdAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	OrigUntil  *time.Time `json:"origUntil"`
	CanRevert  bool       `json:"canRevert"`
	// Superseded: a newer job of the same file exists (it was queued
	// again, or ended since); a retry of this one has nothing to add
	Superseded bool       `json:"superseded"`
	Error      string     `json:"error"`
	StartedAt  *time.Time `json:"startedAt"`
	// Progress is how far the encode is, in percent, while it runs (else 0);
	// Eta the seconds it still needs at the pace it kept so far (0: not
	// known yet).
	Progress int `json:"progress"`
	Eta      int `json:"eta"`
	// Phase is the stage a running job is in: "scan" (the file is read to
	// pick the probe windows), "probe" (the windows are encoded and measured
	// to choose the quality), "encode", "verify" (the result is checked, the
	// header repair included); absent for a job that is not running, and
	// from a server that does not say. PhaseProgress is how far that stage
	// is, 0-100, present with Phase alone. Progress stays the encode's.
	Phase         string `json:"phase,omitempty"`
	PhaseProgress *int   `json:"phaseProgress,omitempty"`
	// File, for a job that is not over, is what its file is and what the job
	// makes of it, as a suggestion says it.
	File *optimize.Suggestion `json:"file,omitempty"`
	// Quality is what the picture was measured at; absent for a job that was
	// not measured (an old one, a music or audio-only one).
	Quality *optimizeQualityView `json:"quality,omitempty"`
}

// optimizeQualityView is the part of a stored quality report the web app
// shows. The rest of the report is the worker's own bookkeeping: the encoder
// it was probed on (a device path), the crop and the rate it chose, what it
// learns the prior from. None of it leaves the server.
type optimizeQualityView struct {
	Tier      string  `json:"tier"`
	Mode      string  `json:"mode"`
	Value     int     `json:"value"`
	SSIM      float64 `json:"ssim"`
	WorstSSIM float64 `json:"worstSsim"`
	WorstP5   float64 `json:"worstP5"`
	WorstLift float64 `json:"worstLift"`
	XPSNR     float64 `json:"xpsnr"`
	VMAF      float64 `json:"vmaf"`
	WorstAtMs int64   `json:"worstAtMs"`
	Windows   int     `json:"windows"`
	// MaxSceneOver: how much the result's 30 s stretch that grew the most
	// is bigger than the source's, a fraction; absent when none grew.
	MaxSceneOver float64 `json:"maxSceneOver,omitempty"`
}

// qualityView is a job's report as the API says it (nil: none).
func qualityView(q *optimize.QualityReport) *optimizeQualityView {
	if q == nil {
		return nil
	}
	return &optimizeQualityView{Tier: q.Tier, Mode: q.Mode, Value: q.Value, SSIM: q.SSIM, WorstSSIM: q.WorstSSIM,
		WorstP5: q.WorstP5, WorstLift: q.WorstLift, XPSNR: q.XPSNR, VMAF: q.VMAF, WorstAtMs: q.WorstAtMs, Windows: q.Windows,
		MaxSceneOver: q.MaxSceneOver}
}

// etaSeconds is how long an encode that is pct percent done since started
// still needs, at the pace it has kept (a stretch it was held for a viewer
// counts as slow): 0 until a few percent are done to tell by, and when done.
func etaSeconds(pct int, started, now time.Time) int {
	if pct < 2 || pct >= 100 || started.IsZero() || !now.After(started) {
		return 0
	}
	return int(now.Sub(started).Seconds() * float64(100-pct) / float64(pct))
}

// canRevert: the newest finished job of its file, with the original still
// there. An older job of a file that was optimized again cannot be reverted:
// the original it kept is not what the file is now. The job's due date is
// cleared when the purge or «Удалить оригиналы» takes the original, so only
// a job that still has one is looked for on the disk (one that somebody
// deleted by hand is not).
func canRevert(j optimize.Job, newestDone map[int64]int64) bool {
	if j.State != optimize.StateDone || newestDone[j.FileID] != j.ID || j.OrigUntil == nil || j.OrigPath == "" {
		return false
	}
	_, err := os.Lstat(j.OrigPath)
	return err == nil
}

// estProbed says the job's EstAfter is its own (optimizeJobView.EstProbed):
// phase is the running job's stage ("" when not known).
func estProbed(j optimize.Job, file *optimize.Suggestion, phase string) bool {
	switch {
	case j.Quality != nil, j.State == optimize.StateSwapping, j.Params.Kind == "audio":
		return true
	case file != nil && file.AudioOnly:
		return true
	}
	return j.State == optimize.StateRunning && (phase == optimize.PhaseEncode || phase == optimize.PhaseVerify)
}

// optimizeRunView is the queue's current run (optimize.Run): what
// «Готово 12 из 235» counts.
type optimizeRunView struct {
	Since     time.Time `json:"since"`
	Total     int       `json:"total"`
	Done      int       `json:"done"`
	Skipped   int       `json:"skipped"`
	Failed    int       `json:"failed"`
	Left      int       `json:"left"`
	Bytes     int64     `json:"bytes"`
	LeftBytes int64     `json:"leftBytes"`
}

// optimizeActive is the state that asks for the jobs which are not over: the
// running ones first, then the queued ones in the queue's order.
const optimizeActive = "active"

var optimizeStates = []string{optimize.StateQueued, optimize.StateRunning, optimize.StateSwapping, optimize.StateDone,
	optimize.StateFailed, optimize.StateSkipped, optimize.StateReverted, optimize.StateCancelled}

func (o *optimizeAPI) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	if state != "" && state != optimizeActive && state != optimize.StateOver && !slices.Contains(optimizeStates, state) {
		writeErr(w, r, http.StatusBadRequest, "Неизвестное состояние задачи")
		return
	}
	var fileIDs []int64
	if s := q.Get("fileIds"); s != "" {
		fileIDs = []int64{}
		for _, f := range strings.Split(s, ",") {
			id, err := strconv.ParseInt(f, 10, 64)
			if err != nil || id <= 0 {
				writeErr(w, r, http.StatusBadRequest, "Неверный id")
				return
			}
			fileIDs = append(fileIDs, id)
		}
	}
	limit, offset := pageParams(r, 100)
	var jobs []optimize.Job
	var err error
	if state == optimizeActive {
		jobs, err = o.svc.Active(r.Context(), offset, limit)
	} else {
		jobs, err = o.svc.Store.List(r.Context(), state, fileIDs, offset, limit)
	}
	if err != nil {
		internalErr(w, r, "optimize jobs", err)
		return
	}
	t, err := o.totals(r)
	if err != nil {
		internalErr(w, r, "optimize totals", err)
		return
	}
	pageFiles := make([]int64, 0, len(jobs))
	for _, j := range jobs {
		pageFiles = append(pageFiles, j.FileID)
	}
	newest, err := o.svc.Store.NewestDone(r.Context(), pageFiles)
	if err != nil {
		internalErr(w, r, "optimize jobs", err)
		return
	}
	newestAny, err := o.svc.Store.NewestJob(r.Context(), pageFiles)
	if err != nil {
		internalErr(w, r, "optimize jobs", err)
		return
	}
	names, err := o.svc.EpisodeNames(r.Context(), pageFiles)
	if err != nil {
		internalErr(w, r, "optimize jobs", err)
		return
	}
	// what the files of the jobs that are not over are: the page shows them as cards
	var open []optimize.Job
	for _, j := range jobs {
		if j.State == optimize.StateQueued || j.State == optimize.StateRunning || j.State == optimize.StateSwapping {
			open = append(open, j)
		}
	}
	files, err := o.svc.Describe(r.Context(), open)
	if err != nil {
		internalErr(w, r, "optimize jobs", err)
		return
	}
	// every job being run (several at the fast pace) with its progress and stage
	runs := map[int64]optimize.RunState{}
	for _, r := range o.svc.RunStates() {
		runs[r.JobID] = r
	}
	now := time.Now()
	out := make([]optimizeJobView, 0, len(jobs))
	for _, j := range jobs {
		v := optimizeJobView{ID: j.ID, FileID: j.FileID, Title: j.Title, Source: j.Source, State: j.State,
			Reason: j.Reason, SizeBefore: j.SizeBefore, SizeAfter: j.SizeAfter, EstAfter: j.EstAfter,
			CreatedAt: j.CreatedAt, FinishedAt: j.FinishedAt, OrigUntil: j.OrigUntil, CanRevert: canRevert(j, newest), Superseded: newestAny[j.FileID] != j.ID, Error: j.Error,
			StartedAt: j.StartedAt, Quality: qualityView(j.Quality)}
		if e, ok := names[j.FileID]; ok {
			v.Show, v.Season, v.Episode = e.Show, e.Season, e.Episode
		}
		if sg, ok := files[j.ID]; ok {
			v.File = &sg
		}
		if r, ok := runs[j.ID]; ok && j.State == optimize.StateRunning {
			v.Progress = r.Percent
			if j.StartedAt != nil {
				v.Eta = etaSeconds(r.Percent, *j.StartedAt, now)
			}
			if r.Phase != "" {
				p := r.PhasePct
				v.Phase, v.PhaseProgress = r.Phase, &p
			}
		}
		v.EstProbed = estProbed(j, v.File, v.Phase)
		out = append(out, v)
	}
	body := map[string]any{"jobs": out, "totals": t}
	// the queue's page also shows how far the run is: null when nothing is to do
	if state == optimizeActive {
		var rv *optimizeRunView
		run, ok, err := o.svc.Store.Run(r.Context())
		if err != nil {
			internalErr(w, r, "optimize run", err)
			return
		}
		if ok {
			rv = &optimizeRunView{Since: run.Since, Total: run.Total, Done: run.Done, Skipped: run.Skipped, Failed: run.Failed,
				Left: run.Left, Bytes: run.Bytes, LeftBytes: run.LeftBytes}
		}
		body["run"] = rv
	}
	// the history's segments say how many each holds
	if state == optimize.StateOver {
		counts, err := o.svc.Store.OverCounts(r.Context())
		if err != nil {
			internalErr(w, r, "optimize counts", err)
			return
		}
		body["counts"] = counts
	}
	writeJSON(w, http.StatusOK, body)
}

// jobAction answers an action on the job of the path: 204, 404 for no such
// job, 409 with a code the web app names for a job that is not in a state
// the action fits.
func (o *optimizeAPI) jobAction(w http.ResponseWriter, r *http.Request, what string, do func(id int64) error) {
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	err := do(id)
	code := ""
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
		return
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, r, http.StatusNotFound, "Задача не найдена")
		return
	case errors.Is(err, optimize.ErrOriginalGone):
		code = "original_gone"
	case errors.Is(err, optimize.ErrNotLatest):
		code = "not_latest"
	case errors.Is(err, optimize.ErrNotCancellable):
		code = "not_cancellable"
	case errors.Is(err, optimize.ErrNotRetryable):
		code = "not_retryable"
	case errors.Is(err, optimize.ErrNothingToQueue):
		code = "nothing_to_queue"
	case errors.Is(err, optimize.ErrNameTaken):
		code = "name_taken"
	default:
		internalErr(w, r, what, err)
		return
	}
	// a code, not a sentence: the web app words it in the viewer's language
	writeJSON(w, http.StatusConflict, map[string]string{"error": code})
}

func (o *optimizeAPI) revert(w http.ResponseWriter, r *http.Request) {
	o.jobAction(w, r, "optimize revert", func(id int64) error { return o.svc.Revert(r.Context(), id) })
}

func (o *optimizeAPI) cancel(w http.ResponseWriter, r *http.Request) {
	o.jobAction(w, r, "optimize cancel", func(id int64) error { return o.svc.Cancel(r.Context(), id) })
}

func (o *optimizeAPI) retry(w http.ResponseWriter, r *http.Request) {
	o.jobAction(w, r, "optimize retry", func(id int64) error { return o.svc.Retry(r.Context(), id) })
}

// deleteOriginals gives up the undo of every finished job at once. The
// bytes freed are answered even when an original could not be deleted (it
// stays, and is tried again by the next purge): the ones that went are gone.
func (o *optimizeAPI) deleteOriginals(w http.ResponseWriter, r *http.Request) {
	freed, err := o.svc.DeleteOriginals(r.Context())
	if errors.Is(err, optimize.ErrOffline) && freed == 0 {
		writeErr(w, r, http.StatusConflict, "Медиадиск недоступен, ничего не удалено. Подключите его и попробуйте ещё раз")
		return
	}
	if err != nil && freed == 0 {
		internalErr(w, r, "optimize delete originals", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"freed": freed})
}
