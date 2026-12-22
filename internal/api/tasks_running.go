package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/mediaimport"
	"github.com/antresol-app/antresol/internal/optimize"
	"github.com/antresol-app/antresol/internal/playlistimport"
	"github.com/antresol-app/antresol/internal/voclean"
)

// RunningJob is one row of «Задачи → Сейчас»: a piece of work the server
// does now, for someone or on its own. Title is what it works on (a film,
// an album; "" when the kind says it all, as a scan); the web app names the
// kind and puts the rest together in the viewer's language.
type RunningJob struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // RunPlayback, RunCopy, RunDownload, RunOptimize, RunScan, RunAddon, RunImport, RunMigrate, or a heavy task's id
	// Title is the work's subject; for an episode the series, with Season,
	// Episode and Subtitle (the episode's own name); for a track its album
	// in Subtitle. An addon's card: its title and Subtitle its hint.
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	Season   int    `json:"season,omitempty"`
	Episode  int    `json:"episode,omitempty"`
	// User is the profile the work is for (its name), Device the device
	// that plays or receives it.
	User   string `json:"user,omitempty"`
	Device string `json:"device,omitempty"`
	// Source: the addon of an addon's work, the service of an import, the
	// sources of a migration (comma-separated ids).
	Source string `json:"source,omitempty"`
	// Mode: a play's direct | remux | transcode; a device copy's copy |
	// transcode; an import's matching | downloading; a migration's dry run
	// "dryRun".
	Mode string `json:"mode,omitempty"`
	// HW is the hardware mode of a transcode ("none": software), Height its
	// picture height (0: the source's), HEVC: it encodes HEVC.
	HW     string `json:"hw,omitempty"`
	Height int    `json:"height,omitempty"`
	HEVC   bool   `json:"hevc,omitempty"`
	// State: why it stands ("queued", "paused": a transcode far enough
	// ahead of its player, "waiting": an addon's download waiting for disk
	// space, "organizing": an addon puts a finished download in place); ""
	// it works now.
	State string `json:"state,omitempty"`
	// Percent done (absent: not known); BytesDone of BytesTotal for a
	// download; Speed × real time of an encode; BytesPerSec of a download.
	Percent     *float64 `json:"percent,omitempty"`
	BytesDone   int64    `json:"bytesDone,omitempty"`
	BytesTotal  int64    `json:"bytesTotal,omitempty"`
	Speed       float64  `json:"speed,omitempty"`
	BytesPerSec int64    `json:"bytesPerSec,omitempty"`
	// PositionSec of DurationSec: where a viewer is (its player's last report).
	PositionSec float64   `json:"positionSec,omitempty"`
	DurationSec float64   `json:"durationSec,omitempty"`
	EtaSec      int       `json:"etaSec,omitempty"`
	StartedAt   time.Time `json:"startedAt,omitzero"`
	// Phase: the compression's stage ("scan", "probe", "encode",
	// "verify"; the jobs API's phase), Percent then that stage's; absent
	// when not known (Percent the encode's).
	Phase string `json:"phase,omitempty"`
	// Link is the app page the row opens ("" none).
	Link string `json:"link,omitempty"`
}

// The kinds of RunningJob besides the heavy tasks' ids (heavy.Tasks) and
// the workers' (BackgroundTask.ID).
const (
	RunPlayback = "playback"
	RunCopy     = "deviceCopy"
	RunDownload = "download"
	RunOptimize = "optimize"
	RunScan     = "scan"
	RunAddon    = "addon"
	RunImport   = "import"
	RunMigrate  = "migrate"
)

// pct is a percent for RunningJob.Percent, within 0..100.
func pct(v float64) *float64 {
	v = min(max(v, 0), 100)
	return &v
}

// The sources of «Сейчас», each the part of its manager it reads.
type (
	// hlsLister: *media.HLSManager.
	hlsLister interface{ Sessions() []media.SessionInfo }
	// copyLister: *media.DeviceCopies.
	copyLister interface{ Jobs() []media.CopyJob }
	// heavyLister: *heavy.Scheduler.
	heavyLister interface{ Running() []heavy.Running }
	// optimizeLister: the compression's running jobs and their progress.
	optimizeLister interface {
		Runs() []optimize.RunState
		InFlight(ctx context.Context) ([]optimize.Job, error)
	}
	// importLister: *playlistimport.Store.
	importLister interface {
		ActiveJob(ctx context.Context) (playlistimport.Job, bool, error)
		Progress(ctx context.Context, jobID int64) (playlistimport.Progress, error)
	}
	// migrateLister: *mediaimport.Service.
	migrateLister interface {
		Current() (id string, done, total int, ok bool)
		Report(id string) (*mediaimport.Report, error)
	}
	// workNamer names what the work is on and for whom.
	workNamer interface {
		item(ctx context.Context, id int64) (itemName, bool)
		fileItem(ctx context.Context, fileID int64) (int64, bool)
		user(ctx context.Context, uid int64) string
	}
)

// optimizeService reads the optimizer's running jobs: the worker's progress
// (Service.RunStates) and the store's jobs in flight.
type optimizeService struct{ s *optimize.Service }

func (o optimizeService) Runs() []optimize.RunState { return o.s.RunStates() }

func (o optimizeService) InFlight(ctx context.Context) ([]optimize.Job, error) {
	return o.s.Store.InFlight(ctx)
}

// itemName is a library item as a row names it.
type itemName struct {
	title, subtitle string
	season, episode int
	link            string
}

// runningSources gathers «Сейчас» from the managers; a nil source has
// nothing to say.
type runningSources struct {
	now      func() time.Time
	names    workNamer
	hls      hlsLister
	live     *LiveWork
	copies   copyLister
	heavy    heavyLister
	workers  []BackgroundTask
	voclean  func() (*voclean.Working, []voclean.Queued) // the cleaned voice-overs' line
	scan     func() library.JobStatus
	optimize optimizeLister
	pending  func(ctx context.Context) []LibraryPendingCard
	imports  importLister
	migrate  migrateLister
}

// list is everything that runs now: plays, copies and downloads for people
// first, then the server's own work.
func (s *runningSources) list(ctx context.Context) []RunningJob {
	out := []RunningJob{}
	out = append(out, s.playback(ctx)...)
	out = append(out, s.deviceCopies(ctx)...)
	out = append(out, s.downloads(ctx)...)
	out = append(out, s.optimizeJobs(ctx)...)
	out = append(out, s.scanJob()...)
	out = append(out, s.workerJobs(ctx)...)
	out = append(out, s.addonJobs(ctx)...)
	out = append(out, s.importJobs(ctx)...)
	out = append(out, s.migrateJobs()...)
	return out
}

// named fills a row's title, episode and link from the item.
func (s *runningSources) named(ctx context.Context, j *RunningJob, itemID int64) {
	if s.names == nil || itemID == 0 {
		return
	}
	if n, ok := s.names.item(ctx, itemID); ok {
		j.Title, j.Subtitle, j.Season, j.Episode, j.Link = n.title, n.subtitle, n.season, n.episode, n.link
	}
}

func (s *runningSources) userName(ctx context.Context, uid int64) string {
	if s.names == nil || uid == 0 {
		return ""
	}
	return s.names.user(ctx, uid)
}

func (s *runningSources) itemOf(ctx context.Context, fileID int64) int64 {
	if s.names == nil || fileID == 0 {
		return 0
	}
	id, _ := s.names.fileItem(ctx, fileID)
	return id
}

// position fills where the viewer is from its player's last report.
func (s *runningSources) position(j *RunningJob, uid, itemID int64) {
	if pos, dur, ok := s.live.Position(uid, itemID); ok {
		j.PositionSec, j.DurationSec = float64(pos)/1000, float64(dur)/1000
		if dur > 0 {
			j.Percent = pct(float64(pos) * 100 / float64(dur))
		}
	}
}

// playback: the HLS sessions (a remux or a transcode, with its hardware
// and speed) and the direct plays.
func (s *runningSources) playback(ctx context.Context) []RunningJob {
	var out []RunningJob
	if s.hls != nil {
		for _, ss := range s.hls.Sessions() {
			item := s.itemOf(ctx, ss.FileID)
			j := RunningJob{ID: "hls:" + ss.ID, Kind: RunPlayback, Mode: ss.Mode, HW: ss.HW, Height: ss.TargetHeight, HEVC: ss.OutHEVC,
				Speed: ss.Speed, User: s.userName(ctx, ss.UserID), Device: ss.Device, StartedAt: ss.StartedAt}
			if ss.Paused {
				j.State = "paused"
			}
			s.named(ctx, &j, item)
			s.position(&j, ss.UserID, item)
			out = append(out, j)
		}
	}
	for _, d := range s.live.Directs() {
		j := RunningJob{ID: "direct:" + strconv.FormatInt(d.UserID, 10) + ":" + strconv.FormatInt(d.FileID, 10), Kind: RunPlayback,
			Mode: "direct", User: s.userName(ctx, d.UserID), Device: d.Device, StartedAt: d.StartedAt}
		s.named(ctx, &j, d.ItemID)
		s.position(&j, d.UserID, d.ItemID)
		out = append(out, j)
	}
	return out
}

// deviceCopies: the copies for the apps' offline saves being made or
// waiting for their turn.
func (s *runningSources) deviceCopies(ctx context.Context) []RunningJob {
	if s.copies == nil {
		return nil
	}
	var out []RunningJob
	for _, c := range s.copies.Jobs() {
		j := RunningJob{ID: "copy:" + c.ID, Kind: RunCopy, Mode: "transcode", HW: c.HW, User: s.userName(ctx, c.UserID), StartedAt: c.StartedAt}
		if c.VideoCopy {
			j.Mode, j.HW = "copy", ""
		}
		j.Device, _ = s.live.CopyAsker(c.ID)
		if c.State == media.CopyQueued {
			j.State, j.StartedAt = "queued", c.QueuedAt
		} else {
			j.Percent = pct(c.Done * 100)
			if el := s.now().Sub(c.StartedAt); c.Done >= 0.02 && c.Done < 1 && el > 0 {
				j.EtaSec = int(el.Seconds() * (1 - c.Done) / c.Done)
			}
		}
		s.named(ctx, &j, s.itemOf(ctx, c.FileID))
		out = append(out, j)
	}
	return out
}

// downloads: the files being sent to devices (an original, a device copy).
func (s *runningSources) downloads(ctx context.Context) []RunningJob {
	var out []RunningJob
	for _, t := range s.live.Transfers() {
		j := RunningJob{ID: "download:" + strconv.FormatInt(t.ID, 10), Kind: RunDownload, User: s.userName(ctx, t.UserID), Device: t.Device,
			BytesDone: t.Done, BytesTotal: t.Total, BytesPerSec: t.BytesPerSec, EtaSec: t.EtaSec, StartedAt: t.StartedAt, Mode: "original"}
		if t.CopyID != "" {
			j.Mode = "copy"
		}
		if t.Total > 0 {
			j.Percent = pct(float64(t.Done) * 100 / float64(t.Total))
		}
		s.named(ctx, &j, s.itemOf(ctx, t.FileID))
		out = append(out, j)
	}
	return out
}

// optimizeJobs: the compression's files being encoded (several at the fast
// pace), each with its percent and how long it has left.
func (s *runningSources) optimizeJobs(ctx context.Context) []RunningJob {
	if s.optimize == nil {
		return nil
	}
	runs := s.optimize.Runs()
	if len(runs) == 0 {
		return nil
	}
	jobs, err := s.optimize.InFlight(ctx)
	if err != nil {
		log.Printf("api: tasks: optimize jobs: %v", err)
		return nil
	}
	byID := map[int64]optimize.Job{}
	for _, oj := range jobs {
		byID[oj.ID] = oj
	}
	var out []RunningJob
	for _, r := range runs {
		oj, ok := byID[r.JobID]
		if !ok {
			continue
		}
		p := r.Percent
		j := RunningJob{ID: "optimize:" + strconv.FormatInt(oj.ID, 10), Kind: RunOptimize, Title: oj.Title, Percent: pct(float64(p)),
			BytesTotal: oj.SizeBefore, Link: "/manage/processing/compression"}
		if oj.StartedAt != nil {
			j.StartedAt = *oj.StartedAt
			j.EtaSec = etaSeconds(p, *oj.StartedAt, s.now())
		}
		// the stage and its percent; the time left is the encode's alone
		if r.Phase != "" {
			j.Phase, j.Percent = r.Phase, pct(float64(r.PhasePct))
			if r.Phase != optimize.PhaseEncode {
				j.EtaSec = 0
			}
		}
		out = append(out, j)
	}
	return out
}

// scanJob: the library scan while it runs.
func (s *runningSources) scanJob() []RunningJob {
	if s.scan == nil {
		return nil
	}
	st := s.scan()
	if !st.Running {
		return nil
	}
	return []RunningJob{{ID: "scan", Kind: RunScan, StartedAt: st.StartedAt, Link: "/manage/settings/library"}}
}

// workerLinks are the settings pages of the heavy tasks («Сейчас» opens them).
var workerLinks = map[string]string{
	heavy.Trickplay: "/manage/settings/processing", heavy.Segments: "/manage/settings/processing",
	heavy.Voclean: "/manage/processing/voclean", heavy.Transcripts: "/manage/settings/ai",
}

// workerJobs: the heavy tasks working now (the cleaned voice-overs, the
// scrub previews, the intros…), each on its item, with the worker's own
// percent of it when it tells one; a worker that works outside the queue
// with a name of what it is on is listed by that name. The compression is
// optimizeJobs' when the server has the optimizer.
func (s *runningSources) workerJobs(ctx context.Context) []RunningJob {
	progress := map[string]func() (string, int, bool){}
	for _, w := range s.workers {
		if w.Progress == nil {
			continue
		}
		progress[w.ID] = func() (string, int, bool) {
			p := w.Progress()
			return p.Now, p.NowPercent, p.Running
		}
	}
	skip := func(task string) bool { return task == heavy.Optimize && s.optimize != nil }
	var out []RunningJob
	listed := map[string]bool{}
	if s.heavy != nil {
		for _, r := range s.heavy.Running() {
			if skip(r.Task) {
				continue
			}
			listed[r.Task] = true
			j := RunningJob{ID: r.Task + ":" + strconv.FormatInt(r.Item, 10), Kind: r.Task, StartedAt: r.Since}
			s.named(ctx, &j, r.Item)
			if j.Link == "" || workerLinks[r.Task] != "" {
				j.Link = workerLinks[r.Task]
			}
			if r.Task == heavy.Voclean && s.voclean != nil {
				cur, _ := s.voclean()
				vocleanProgress(&j, cur, r.Item)
			}
			if p := progress[r.Task]; p != nil {
				if now, nowPct, _ := p(); now != "" {
					j.Percent = pct(float64(nowPct))
					if j.Title == "" {
						j.Title = now
					}
				}
			}
			out = append(out, j)
		}
	}
	for _, w := range s.workers {
		if listed[w.ID] || skip(w.ID) || progress[w.ID] == nil {
			continue
		}
		if now, nowPct, running := progress[w.ID](); running && now != "" {
			out = append(out, RunningJob{ID: w.ID, Kind: w.ID, Title: now, Percent: pct(float64(nowPct)), Link: workerLinks[w.ID]})
		}
	}
	return out
}

// addonStates are the addon card statuses «Сейчас» lists (paused and
// failed ones do nothing now).
var addonStates = map[string]string{"active": "", "waiting": "waiting", "organizing": "organizing"}

// addonJobs: the titles on their way into the library that addons report
// (library.pending: a download, a recording), with their bytes.
func (s *runningSources) addonJobs(ctx context.Context) []RunningJob {
	if s.pending == nil {
		return nil
	}
	var out []RunningJob
	for _, c := range s.pending(ctx) {
		state, ok := addonStates[c.Pending.Status]
		if !ok {
			continue
		}
		addon, _, _ := strings.Cut(c.Pending.Key, ":")
		j := RunningJob{ID: "addon:" + c.Pending.Key, Kind: RunAddon, Title: c.Title, Subtitle: c.Pending.Hint, Source: addon, State: state,
			BytesDone: c.Pending.Done, BytesTotal: c.Pending.Size, Link: c.Pending.Href}
		if c.Pending.Size > 0 {
			j.Percent = pct(float64(c.Pending.Done) * 100 / float64(c.Pending.Size))
		}
		out = append(out, j)
	}
	return out
}

// importJobs: «Импорт медиатеки» matching or downloading, with the share of
// its songs done.
func (s *runningSources) importJobs(ctx context.Context) []RunningJob {
	if s.imports == nil {
		return nil
	}
	job, ok, err := s.imports.ActiveJob(ctx)
	if err != nil || !ok {
		if err != nil {
			log.Printf("api: tasks: import job: %v", err)
		}
		return nil
	}
	j := RunningJob{ID: "import:" + strconv.FormatInt(job.ID, 10), Kind: RunImport, Source: job.Service, Mode: job.Status,
		User: s.userName(ctx, job.UserID), Link: "/manage/import"}
	if job.StartedAt != nil {
		j.StartedAt = *job.StartedAt
	}
	if p, err := s.imports.Progress(ctx, job.ID); err == nil && p.Total > 0 {
		done := p.Done + p.Have + p.NotFound + p.Failed + p.Skipped + p.Review
		if job.Status == playlistimport.StatusMatching {
			done += p.Matched + p.Queued + p.Downloading
		}
		j.Percent = pct(float64(done) * 100 / float64(p.Total))
	}
	return []RunningJob{j}
}

// migrateJobs: «Переезд» while it runs: its sources, how many are done.
func (s *runningSources) migrateJobs() []RunningJob {
	if s.migrate == nil {
		return nil
	}
	id, done, total, ok := s.migrate.Current()
	if !ok {
		return nil
	}
	j := RunningJob{ID: "migrate:" + id, Kind: RunMigrate, Link: "/manage/migrate"}
	if rep, err := s.migrate.Report(id); err == nil && rep != nil {
		j.Source, j.StartedAt = strings.Join(rep.Sources, ","), rep.StartedAt
		if total == 0 {
			total = len(rep.Sources)
		}
		if rep.DryRun {
			j.Mode = "dryRun"
		}
	}
	if total > 0 {
		j.Percent = pct(float64(done) * 100 / float64(total))
	}
	return []RunningJob{j}
}

// libNamer names items, files and profiles from the library and the
// accounts, each once per list.
type libNamer struct {
	lib   *library.Repo
	users *auth.Store
	items map[int64]itemName
	files map[int64]int64
	names map[int64]string
	// tr: movies' and series' titles and episodes' names in the viewer's
	// language (the cached TMDB text, as the cards show them); nil: stored
	tr *lib
}

func newLibNamer(lib *library.Repo, users *auth.Store) *libNamer {
	return &libNamer{lib: lib, users: users, items: map[int64]itemName{}, files: map[int64]int64{}, names: map[int64]string{}}
}

// translated is n's name of it in the viewer's language: a movie's or a
// series' title, an episode's series and name (top: its series).
func (n *libNamer) translated(ctx context.Context, it, top library.Item, out itemName) itemName {
	if n.tr == nil || n.tr.Translations == nil {
		return out
	}
	switch it.Kind {
	case library.KindMovie, library.KindSeries:
		out.title = translatedTitle(n.tr.cachedTranslation(ctx, it, metaOf(it)), out.title)
	case library.KindEpisode:
		if top.Kind == library.KindSeries {
			t := n.tr.cachedTranslation(ctx, top, metaOf(top))
			out.title = translatedTitle(t, out.title)
			out.subtitle, _ = translatedEpisode(t, it)
		}
	}
	return out
}

func (n *libNamer) user(ctx context.Context, uid int64) string {
	if v, ok := n.names[uid]; ok {
		return v
	}
	var name string
	if n.users != nil {
		if u, err := n.users.Get(ctx, uid); err == nil {
			name = u.Name
		}
	}
	n.names[uid] = name
	return name
}

func (n *libNamer) fileItem(ctx context.Context, fileID int64) (int64, bool) {
	if v, ok := n.files[fileID]; ok {
		return v, v != 0
	}
	var id int64
	if n.lib != nil {
		if f, err := n.lib.FileByID(ctx, fileID); err == nil {
			id = f.ItemID
		}
	}
	n.files[fileID] = id
	return id, id != 0
}

func (n *libNamer) item(ctx context.Context, id int64) (itemName, bool) {
	if v, ok := n.items[id]; ok {
		return v, v.title != ""
	}
	var out itemName
	if n.lib != nil {
		if it, err := n.lib.Item(ctx, id); err == nil {
			top := it
			out = nameOf(it, func(pid int64) (library.Item, bool) {
				p, err := n.lib.Item(ctx, pid)
				if err == nil {
					top = p
				}
				return p, err == nil
			})
			out = n.translated(ctx, it, top, out)
		} else if !errors.Is(err, library.ErrNotFound) {
			log.Printf("api: tasks: item %d: %v", id, err)
		}
	}
	n.items[id] = out
	return out, out.title != ""
}

// nameOf names an item for a row: an episode by its series (with the season,
// the number and its own name), a track with its album, the rest by
// themselves; with the page that shows it.
func nameOf(it library.Item, parent func(int64) (library.Item, bool)) itemName {
	id := strconv.FormatInt(it.ID, 10)
	switch it.Kind {
	case library.KindEpisode:
		n := itemName{title: it.Title, season: it.SeasonNo, episode: it.EpisodeNo}
		top := it
		for i := 0; i < 3 && top.ParentID != 0 && top.Kind != library.KindSeries; i++ {
			p, ok := parent(top.ParentID)
			if !ok {
				break
			}
			top = p
		}
		if top.Kind == library.KindSeries {
			n.title, n.subtitle = top.Title, it.Title
			n.link = "/item/" + strconv.FormatInt(top.ID, 10)
		}
		return n
	case library.KindMovie, library.KindSeries:
		return itemName{title: it.Title, link: "/item/" + id}
	case library.KindTrack:
		n := itemName{title: it.Title}
		if p, ok := parent(it.ParentID); ok && it.ParentID != 0 && p.Kind == library.KindAlbum {
			n.subtitle, n.link = p.Title, "/music/album/"+strconv.FormatInt(p.ID, 10)
		}
		return n
	case library.KindAlbum:
		return itemName{title: it.Title, link: "/music/album/" + id}
	case library.KindAudiobook:
		return itemName{title: it.Title, link: "/books/audiobook/" + id}
	case library.KindBook:
		return itemName{title: it.Title, link: "/books/" + id}
	}
	return itemName{title: it.Title}
}

// addonPending asks the addons for the household's titles on their way
// (library.pending, as an admin sees them).
func addonPending(hooks *addons.Hooks, admin auth.User, lang string) func(ctx context.Context) []LibraryPendingCard {
	if hooks == nil {
		return nil
	}
	return func(ctx context.Context) []LibraryPendingCard {
		var out []LibraryPendingCard
		who := &addonkit.User{ID: admin.ID, UID: admin.UID, Name: admin.Name, IsAdmin: true, Lang: lang}
		hooks.Each(ctx, "library.pending", who, addonkit.PendingQuery{Scope: "all"}, func(id string, raw json.RawMessage) {
			var ans addonkit.PendingAnswer
			if json.Unmarshal(raw, &ans) != nil {
				return // that addon is left out
			}
			for _, pc := range ans.Cards {
				if c, ok := pendingCardOf(id, pc, true); ok {
					out = append(out, c)
				}
			}
		})
		return out
	}
}

// runningOf is «Сейчас» for an admin's request.
func runningOf(ctx context.Context, deps Deps, admin auth.User) []RunningJob {
	return runningSourcesOf(ctx, deps, admin).list(ctx)
}

// runningSourcesOf are the server's managers for an admin's request.
func runningSourcesOf(ctx context.Context, deps Deps, admin auth.User) *runningSources {
	names := newLibNamer(deps.Library, deps.Users)
	names.tr = &lib{Deps: deps}
	s := &runningSources{now: time.Now, names: names, live: deps.Live, workers: deps.Background,
		pending: addonPending(deps.AddonHooks, admin, i18n.FromContext(ctx))}
	if l, ok := deps.HLS.(hlsLister); ok && deps.HLS != nil {
		s.hls = l
	}
	if deps.DeviceCopies != nil {
		s.copies = deps.DeviceCopies
	}
	if q, ok := deps.Heavy.(heavyLister); ok && deps.Heavy != nil {
		s.heavy = q
	}
	if deps.Jobs != nil {
		s.scan = deps.Jobs.Status
	}
	if deps.Optimize != nil {
		s.optimize = optimizeService{deps.Optimize}
	}
	if deps.PlaylistImport != nil && deps.PlaylistImport.Store != nil {
		s.imports = deps.PlaylistImport.Store
	}
	if deps.MediaImport != nil {
		s.migrate = deps.MediaImport
	}
	if deps.Voclean != nil {
		s.voclean = deps.Voclean.Line
	}
	return s
}
