package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/antresol-app/antresol/internal/accounts"
	"github.com/antresol-app/antresol/internal/accounts/goodreads"
	"github.com/antresol-app/antresol/internal/accounts/myshows"
	"github.com/antresol-app/antresol/internal/accounts/shikimori"
	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/animemap"
	"github.com/antresol-app/antresol/internal/api"
	"github.com/antresol-app/antresol/internal/audioml"
	"github.com/antresol-app/antresol/internal/audioserve"
	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/channels"
	"github.com/antresol-app/antresol/internal/config"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/discovery"
	"github.com/antresol-app/antresol/internal/disk"
	"github.com/antresol-app/antresol/internal/events"
	"github.com/antresol-app/antresol/internal/extsvc"
	"github.com/antresol-app/antresol/internal/files"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/iptv"
	"github.com/antresol-app/antresol/internal/jellyfin"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/localmodels"
	"github.com/antresol-app/antresol/internal/loudness"
	"github.com/antresol-app/antresol/internal/lyrics"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/mediaimport"
	"github.com/antresol-app/antresol/internal/metadata"
	"github.com/antresol-app/antresol/internal/metadata/animeseason"
	"github.com/antresol-app/antresol/internal/metadata/booknames"
	"github.com/antresol-app/antresol/internal/metadata/tmdb"
	"github.com/antresol-app/antresol/internal/music"
	"github.com/antresol-app/antresol/internal/notify"
	"github.com/antresol-app/antresol/internal/opds"
	"github.com/antresol-app/antresol/internal/optimize"
	"github.com/antresol-app/antresol/internal/playlistimport"
	"github.com/antresol-app/antresol/internal/progress"
	"github.com/antresol-app/antresol/internal/publicurl"
	"github.com/antresol-app/antresol/internal/releaseprefs"
	"github.com/antresol-app/antresol/internal/screentime"
	"github.com/antresol-app/antresol/internal/segments"
	"github.com/antresol-app/antresol/internal/subsonic"
	"github.com/antresol-app/antresol/internal/together"
	"github.com/antresol-app/antresol/internal/tracking"
	"github.com/antresol-app/antresol/internal/transcript"
	"github.com/antresol-app/antresol/internal/trickplay"
	"github.com/antresol-app/antresol/internal/version"
	"github.com/antresol-app/antresol/internal/voclean"
	"github.com/antresol-app/antresol/internal/vofit"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == announceCommand {
		if err := runAnnounce(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == serviceProfileCommand {
		if err := runServiceProfile(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "vault "+serviceProfileCommand+":", err)
			os.Exit(1)
		}
		return
	}
	err := run()
	if errors.Is(err, errRestart) {
		// everything is shut down and the database closed: start again in
		// place (the same pid), now with the folders that were picked
		err = restartSelf()
		if err != nil {
			err = fmt.Errorf("restart: %w", err) // exit: the container's restart policy starts it
		}
	}
	if err != nil {
		log.Fatal(err)
	}
}

// core is what every build serves: the library, its playback and the
// client protocols. The sources build adds its own features on top of it
// through its own wiring; the core build has none (wire_library.go).
type core struct {
	cfg      config.Config
	ctx      context.Context
	db       *sql.DB
	repo     *library.Repo
	jobs     *library.Jobs
	images   *metadata.Images
	meta     metaSources
	bus      *events.Bus
	disk     *disk.Monitor
	progress *progress.Store
	// mediaImport is «Переезд»: the import from Jellyfin, Kavita and
	// Audiobookshelf (the sources build adds its own sources).
	mediaImport *mediaimport.Service
	// playlists is «Импорт медиатеки»: playlists and favourites from files
	// (another build adds more).
	playlists *playlistimport.Service
	// LibraryReady says whether the first scan is done (and why not).
	libraryReady func() (bool, string)
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	pins, err := addonPins(cfg) // a bad VAULT_ADDONS_PIN stops the start (exit 1)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return err
	}
	database, err := db.Open(filepath.Join(cfg.DataDir, "vault.db"))
	if err != nil {
		return err
	}
	defer database.Close()
	secureDataDir(cfg.DataDir, "vault.db")

	// the library folders picked in the first-run wizard or the settings win
	// over VAULT_*_DIR; envFolders are what a reset goes back to
	envFolders := cfg.Folders()
	cfg = applyFolderSettings(context.Background(), cfg, database)
	for _, h := range cfg.PathHints(nil) {
		log.Print(h)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// «Настройки сервера → Медиатека» restarts the server to use other folders
	restart := &restarter{stop: stop, ctx: ctx, grace: restartGrace}

	repo := library.NewRepo(database)
	// the folders' marks («Только для взрослых», «Скрыть из общих
	// подборок»): from the settings, changed live by «Медиатека»
	var folderFlags atomic.Pointer[library.FolderFlags]
	initFlags := api.FolderFlags(cfg.Folders(), cfg.Abs)
	folderFlags.Store(&initFlags)
	repo.SetFolderFlags(initFlags)
	// folders taken out of the library by the last save: their files go
	// before the first scan (a scan of the old folders may have brought them
	// back before the restart)
	forgetFolders(context.Background(), database, repo, cfg)
	jobs := &library.Jobs{
		Scanner: &library.Scanner{Repo: repo, MediaRoot: cfg.MediaRoot,
			Movies: cfg.Abs(cfg.MoviesDir), Series: cfg.Abs(cfg.SeriesDir), Music: cfg.Abs(cfg.MusicDir),
			Ebooks: cfg.Abs(cfg.EbooksDir), Audiobooks: cfg.Abs(cfg.AudiobooksDir), Comics: cfg.Abs(cfg.ComicsDir),
			More:   moreFolders(cfg),
			Flags:  func() library.FolderFlags { return *folderFlags.Load() },
			ArtDir: filepath.Join(cfg.DataDir, "images"),
			Chapters: func(ctx context.Context, path string) ([]library.ChapterInput, error) {
				chs, err := media.Chapters(ctx, cfg.FFprobe, path)
				out := make([]library.ChapterInput, len(chs))
				for i, c := range chs {
					out[i] = library.ChapterInput{Title: c.Title, StartMs: c.StartMs, EndMs: c.EndMs}
				}
				return out, err
			},
			// An unmounted media disk leaves an empty folder on the root
			// disk: scans do not prune while it is missing (another build runs the
			// same check).
			StorageOffline: storageOffline(cfg)},
		Probe: func(ctx context.Context, path string) (string, int64, error) {
			p, err := media.ProbeLowPriority(ctx, cfg.FFprobe, path)
			if err != nil {
				return "", 0, err
			}
			b, err := json.Marshal(p)
			return string(b), p.DurationMs, err
		},
	}
	images := &metadata.Images{Dir: filepath.Join(cfg.DataDir, "images"), UserAgent: version.UserAgent}
	metaSrc := buildEnrichers(cfg, repo, images, slog.Default(), subtitleDeps{DB: database, DataDir: cfg.DataDir,
		Settings: func(ctx context.Context) ([]string, bool) {
			s, err := api.LoadAppSettings(ctx, database, api.AppSettings{})
			if err != nil {
				log.Printf("subtitles: settings: %v", err)
			}
			return s.SubtitleSettings()
		}})
	jobs.Enrichers, jobs.SlowEnrichers = metaSrc.Fast, metaSrc.Slow
	// «Внешние сервисы»: the environment, else the admin's choice, else
	// the defaults; every client below asks its switch before a request,
	// so a saved choice applies without a restart
	external := extsvc.New(cfg.ExternalEnv)
	if c, err := api.LoadExternalChoice(ctx, database); err != nil {
		log.Printf("external services: %v (using defaults)", err)
	} else {
		external.Apply(c)
	}
	if metaSrc.Wikidata != nil {
		metaSrc.Wikidata.Enabled = external.Gate(extsvc.Wikidata)
	}

	// the transcodes' GPU: auto tries the machine's with a test encode
	// each; «Настройки сервера → Перекодирование» overrides VAULT_HWACCEL*
	// (stored, applied at once to new sessions)
	accel := &media.Accel{FFmpeg: cfg.FFmpeg}
	hwDefaults := media.AccelConfig{Mode: cfg.HWAccel, Device: cfg.HWAccelDevice, Tonemap: true, HEVC: true}
	hwCfg, _, err := api.LoadTranscodingSettings(ctx, database, hwDefaults)
	if err != nil {
		log.Printf("transcoding settings: %v (using VAULT_HWACCEL)", err)
	}
	hwStatus := accel.Apply(ctx, hwCfg, false)
	hw := hwStatus.Mode
	for _, p := range hwStatus.Probes {
		if !p.OK {
			log.Printf("media: hardware test encode %s failed: %s", p.Mode, p.Error)
		}
	}
	// Session segments live in VAULT_TRANSCODE_DIR (the media disk in
	// compose, not the config volume); dirs left by a crash are wiped here.
	// Audio transcodes have their own 4 slots (not HLS's); Subsonic shares them.
	audioTr := &media.AudioTranscoder{FFmpeg: cfg.FFmpeg, Limit: 4}
	hls := &media.HLSManager{FFmpeg: cfg.FFmpeg, WorkDir: cfg.TranscodeDir, HW: hw, Accel: accel, MaxBytes: cfg.TranscodeMaxBytes}
	defer hls.Close()
	// The native app's offline copies (MP4) and comic page zips; copies run
	// one at a time, beside the HLS segments on the media disk by default.
	// The type's zero MaxAge is its 7-day default, so "off" is negative there.
	deviceCopies := &media.DeviceCopies{Dir: cfg.DeviceCopyDir, MaxBytes: cfg.DeviceCopyMaxBytes, MaxAge: cmp.Or(cfg.DeviceCopyMaxAge, -1), FFmpeg: cfg.FFmpeg, HW: hw, Accel: accel}
	deviceCopies.Start() // deletes partial copies left by a crash and copies idle past MaxAge
	defer deviceCopies.Close()

	bus := &events.Bus{}
	// open pages reload when a scan or an enrichment changed the library
	jobs.OnChanged = func() {
		bus.Publish(events.Event{Type: events.LibraryUpdated, Data: map[string]any{}})
	}
	progStore := progress.New(database)
	// the media disk's fill level (GET /api/disk; disk.warning is watched for
	// only by a server that downloads into it)
	mon := &disk.Monitor{Root: cfg.MediaRoot, Offline: storageOffline(cfg), Bus: bus}
	libraryReady := func() (bool, string) {
		// matching by path needs the library: wait for the first scan
		st := jobs.Status()
		if !st.Running && !st.FinishedAt.IsZero() {
			return true, ""
		}
		return false, "Медиатека ещё сканируется — подождите"
	}
	// «Переезд»: always there; a service whose files are not mounted under
	// VAULT_IMPORT_DIR is «Не найден». (Profiles are set once they exist.)
	jfDB, kvDB, absDB := mediaimport.DefaultPaths(cfg.ImportDir)
	mediaImport := mediaimport.NewService(&mediaimport.Service{
		Library: repo, Progress: progStore, Jellyfin: jfDB, Kavita: kvDB, ABS: absDB, ImportPaths: cfg.ImportPaths,
		ReportDir: filepath.Join(cfg.DataDir, "migrate"), TmpDir: filepath.Join(cfg.DataDir, "tmp", "migrate"),
		BaseCtx: ctx, Bus: bus, Log: slog.Default().With("component", "migrate"), LibraryReady: libraryReady,
	})
	// «Импорт медиатеки»: the preview shows the disk, except on a
	// library-only server (nobody's business there)
	importDisk := mon.Usage
	if cfg.LibraryOnly {
		importDisk = nil
	}
	playlists := newPlaylistImport(database, bus, repo, metaSrc.MusicBrainz, importDisk)
	c := core{cfg: cfg, ctx: ctx, db: database, repo: repo, jobs: jobs, images: images, meta: metaSrc, bus: bus, disk: mon, progress: progStore,
		mediaImport: mediaImport, playlists: playlists, libraryReady: libraryReady}
	ext, err := newExtras(c)
	if err != nil {
		return err
	}
	defer ext.close()

	// Saved settings apply live: «Язык метаданных» (and the sources build's own).
	settingsDefaults := ext.settingsDefaults()
	var trickWorker *trickplay.Worker // set below; Kick is nil-safe
	var chans *channels.Service       // set below
	metaLang := ""
	// the public address: VAULT_PUBLIC_URL, else «Адрес сервера» as saved
	publicAddr := publicurl.New(cfg.PublicURL)
	// «Запросы детей»: the core's own switch, no addon needed
	requestsSwitch := &api.RequestsSwitch{}
	// «Вход на ТВ»: what a TV reads before anyone is signed in
	tvSignIn := &api.TVSignInSwitch{}
	applySettings := func(s api.AppSettings) {
		ext.applySettings(s)
		requestsSwitch.Apply(s)
		tvSignIn.Apply(s)
		publicAddr.SetSaved(s.PublicURL)
		// «Превью при перемотке» turned on: the queue starts now
		if s.Trickplay {
			trickWorker.Kick()
		}
		// «Язык метаданных»: the language of future scans and enrichment
		if metaSrc.TMDB != nil {
			metaSrc.TMDB.SetLanguage(i18n.TMDB(s.MetadataLanguageOrDefault()))
		}
		// and of the live channels' audio and subtitle names
		metaLang = s.MetadataLanguageOrDefault()
		if chans != nil {
			chans.SetLanguage(metaLang)
		}
	}
	if saved, err := api.LoadAppSettings(ctx, database, settingsDefaults); err != nil {
		log.Printf("settings: %v (using defaults)", err)
	} else {
		applySettings(saved)
	}
	// what reads it once at startup (discovery's offer to the apps) gets the one in force
	cfg.PublicURL = publicAddr.Get()

	// File browser.
	// a library-only server browses only the library's folders. The disk's
	// figures (size, free, «Другое») are reported on every server, but to
	// admins alone: /api/files/usage gives a member only the categories
	fileRoots := append(files.DefaultRoots(cfg), files.MoreLibraryRoots(cfg)...)
	if cfg.LibraryOnly {
		fileRoots = files.LibraryOnlyRoots(fileRoots)
	}
	extraRoots, err := files.ExtraRoots(cfg.ExtraRoots)
	if err != nil {
		return fmt.Errorf("VAULT_EXTRA_ROOTS: %w", err)
	}
	fileRoots = append(fileRoots, extraRoots...)
	// addons' file holds: kept from start (Load below), so the file browser
	// protects held data before any addon runs
	var holds *addons.Holds
	if cfg.Addons {
		holds = newAddonHolds(database, fileRoots)
	}
	fileCfg := files.ServiceConfig{
		LibraryOnly: cfg.LibraryOnly,
		Sandbox:     files.NewSandbox(cfg.MediaRoot, fileRoots),
		DB:          database, Library: repo, DataDir: cfg.DataDir, FFmpeg: cfg.FFmpeg, FFprobe: cfg.FFprobe,
		Changed: func(...string) { jobs.Trigger() }, // the scanner covers all video roots
		// deleting a library item: only inside the scanner's folders, never
		// while the media disk is away (read at the call)
		LibraryRoots: jobs.Scanner.AllRoots(),
		Offline: func() string {
			if f := jobs.Scanner.StorageOffline; f != nil {
				return f()
			}
			return ""
		},
		// no scan runs (nor brings rows back) while an item's files move
		Hold: jobs.Scanner.Hold, // waits for a running scan a few seconds at most
	}
	ext.fileHooks(&fileCfg)
	if holds != nil {
		// both builds: the build's own hooks (if any) stay behind the holds
		holds.Wrap(&fileCfg)
	}
	fileSvc := files.NewService(fileCfg)

	if len(cfg.TrustedProxies) == 0 {
		log.Printf("auth: WARNING! VAULT_TRUSTED_PROXIES is not set. Behind a reverse proxy (Nginx Proxy Manager) every internet visitor looks like the proxy: one stranger's 5 wrong passwords lock password logins for everyone, and remote caps do not apply. Set VAULT_TRUSTED_PROXIES to the proxy address.")
	}

	// One login throttle for the web, Subsonic and OPDS: guessing an app
	// password also locks the web login from that address.
	users, network, throttle := auth.NewStore(database), &auth.Network{Trusted: cfg.TrustedNets, Proxies: cfg.TrustedProxies, Hosts: &auth.HostPolicy{Extra: cfg.TrustedHosts, Public: publicAddr.Get}}, auth.NewThrottle()
	musicStore := music.New(database)
	// apps recognise this server by its id (GET /api/health)
	serverID, err := api.LoadServerID(ctx, database)
	if err != nil {
		return fmt.Errorf("server id: %w", err)
	}
	// media keys (?mk=) let AVPlayer and AirPlay fetch the app's media
	mkSecret, err := auth.LoadOrCreateSecret(ctx, database, "media_key_secret")
	if err != nil {
		return fmt.Errorf("media key secret: %w", err)
	}
	sessions := auth.NewSessions(database)
	// «Уведомления на почту»: digests from the Kindle mail account; the
	// links of the letters are signed with their own secret
	notifySecret, err := auth.LoadOrCreateSecret(ctx, database, "notify_secret")
	if err != nil {
		return fmt.Errorf("notify secret: %w", err)
	}
	notifier := &notify.Service{DB: database, Users: users, Secret: notifySecret, PublicURLOf: publicAddr.Get,
		Mail: api.NotifyMail(func(ctx context.Context) (api.AppSettings, error) {
			return api.LoadAppSettings(ctx, database, settingsDefaults)
		}),
		Relay: notify.RelayFromEnv(), Log: slog.Default().With("component", "notify")}
	// «Смотреть вместе»: its invitations are a push topic only where the voice
	// service's address is set (VAULT_TOGETHER_RTC_URL)
	if cfg.TogetherRTCURL != "" {
		notifier.TogetherOn = func(context.Context) bool { return true }
	}
	// a kid's request whose title reached the library is news for the kid
	notifier.Collectors = append(notifier.Collectors, notifier.RequestsInLibrary(repo.FindTitleID))
	// the app badge: what a profile plays is seen (a report of the player,
	// an import, a reading position; under a managed account of a separate
	// history it is its person who has seen it), so it leaves the badge
	progStore.OnTouched = func(ctx context.Context, uid, itemID int64) {
		if err := notifier.SeenPlayed(ctx, uid, itemID); err != nil && ctx.Err() == nil {
			slog.Warn("notify: seen", "err", err)
		}
	}
	ext.notifyHooks(notifier)
	// .ts / .m2ts films become .mkv after a scan (seeks in seconds, not
	// half a minute); its own worker, so a long repack never holds a scan
	// (new repacks only with VAULT_REPACK_TS=on; the kept originals go either way)
	repacker := &library.Repacker{DB: database, Scanner: jobs.Scanner, FFmpeg: cfg.FFmpeg, FFprobe: cfg.FFprobe,
		Keep: 7 * 24 * time.Hour, Off: !cfg.RepackTS}
	// song words of the library's tracks, fetched in the background and
	// kept (LRCLIB, one request a second; while «Внешние сервисы» has it on)
	var lyricsAuto *lyrics.Auto
	if cfg.LRCLibURL != "" {
		bg := lyrics.NewAt(cfg.LRCLibURL, version.UserAgent)
		bg.Limit = &metadata.Limiter{Interval: time.Second}
		bg.Enabled = external.Gate(extsvc.Lyrics)
		lyricsAuto = &lyrics.Auto{Client: bg, Repo: repo, Log: slog.Default()}
	}
	// recap, intro and credits of the library's videos: chapters, the
	// online databases (while «Внешние сервисы» has them on) and the
	// server's own analysis, a season at a time in the background
	var segOnline *segments.Online
	if cfg.SegmentsOnline {
		segOnline = segments.NewOnline(version.UserAgent)
		segOnline.Gate = external.Gate(extsvc.Segments)
	}
	// reads of the media disk (stream and HLS segment reads, downloads,
	// an HLS ffmpeg running) are someone watching, until 2 min of quiet;
	// heartbeats and progress saves of a paused player are not
	playback := &media.Activity{}
	watching := func() bool {
		return hls.Reading(segments.PlaybackIdle) || playback.Reading(segments.PlaybackIdle)
	}
	// and the web app's page loads, for a few seconds (browseQuiet): the
	// heavy tasks below pause (SIGSTOP) while someone watches or browses
	browsing := &media.Activity{}
	segWorker := &segments.Worker{Store: segments.Store{DB: database}, FFmpeg: cfg.FFmpeg, FFprobe: cfg.FFprobe,
		Online: segOnline, Log: slog.Default(), CacheDir: filepath.Join(cfg.DataDir, "segments"),
		Busy: func() bool { return watching() || browsing.Reading(browseQuiet) }}
	// the media optimizer: re-encodes library files smaller, one at a time at
	// the lowest priority, in its turn of the heavy tasks' queue (below); an
	// addon's hold on a path keeps it out (the holds load below, so the
	// lookup reads them at the call; without addons nothing is held)
	optWorker := &optimize.Worker{Accel: accel, FFmpeg: cfg.FFmpeg, FFprobe: cfg.FFprobe, Busy: segWorker.Busy,
		TmpDir: filepath.Join(cfg.DataDir, "tmp", "optimize"), Log: slog.Default().With("component", "optimize")}
	optSvc := &optimize.Service{DB: database, Store: optimize.Store{DB: database}, Scanner: jobs.Scanner,
		Checker: optimize.Checker{DB: database, Held: func(path string) bool {
			if holds == nil {
				return false
			}
			_, _, _, ok := holds.Lookup(path)
			return ok
		}},
		Abort: optWorker.Abort, Kick: optWorker.Kick, Running: optWorker.Running, Phase: optWorker.Phase, Runs: optWorker.Runs, Order: optWorker.Order, Log: slog.Default().With("component", "optimize")}
	optWorker.Svc = optSvc
	if cfg.LibraryOnly {
		// the compression's savings (GET /api/admin/optimize/savings) name no disks here; how full the
		// media disk is an administrator reads in «Состояние», GET /api/disk and server_status
		optSvc.Volumes = func() []disk.Volume { return nil }
	}
	// scrub previews of the library's videos (DataDir/trickplay), a file at
	// a time, at the lowest priority; «Превью при перемотке» (on by default)
	// turns them off and deletes them, «Место для превью» bounds them; a file
	// without a keyframe index (Matroska without Cues) is read in one pass,
	// the index cached beside the remux's
	keyIndexes := media.KeyIndexCache{Dir: filepath.Join(cfg.TranscodeDir, "keyindex")}
	trickWorker = &trickplay.Worker{DB: database, Dir: filepath.Join(cfg.DataDir, "trickplay"), FFmpeg: cfg.FFmpeg,
		Log: slog.Default(), Busy: segWorker.Busy,
		Offline: func() string {
			if f := jobs.Scanner.StorageOffline; f != nil {
				return f()
			}
			return ""
		},
		KeyIndex: func(path string) error { _, _, err := keyIndexes.Get(path); return err },
		Settings: func(ctx context.Context) (bool, int64) {
			s, err := api.LoadAppSettings(ctx, database, api.AppSettings{})
			if err != nil {
				log.Printf("trickplay: settings: %v", err)
			}
			return s.Trickplay, s.TrickplayBudgetBytes()
		}}
	// «Выравнивание громкости»: the loudness of the tracks without
	// ReplayGain tags, a track at a time, at the lowest priority; album gains
	// from all of an album's tracks
	loudWorker := &loudness.Worker{DB: database, FFmpeg: cfg.FFmpeg, Log: slog.Default(), Busy: segWorker.Busy}
	// «Очищено»: voice-overs with the original speech subtracted
	// (VAULT_CLEANED_AUDIO_DIR), a file at a time, what is being watched first; at
	// the lowest priority; held while the media disk is away or the
	// tracks' disk is short of room
	vocWorker := &voclean.Worker{DB: database, FFmpeg: cfg.FFmpeg, FFprobe: cfg.FFprobe, DataDir: cfg.DataDir, Dir: cfg.CleanedAudioDir, Log: slog.Default(),
		Studios: releaseprefs.Store{DB: database}.Studios, Busy: segWorker.Busy, MaxDecoderRSS: decoderMemory(cfg.VocleanDecoderMemoryPct),
		// «Обработать всю медиатеку»: the old files whenever nobody watches,
		// not only in the queue's window
		Backfill: func(ctx context.Context) bool { return api.LoadVocleanBackfill(ctx, database) },
		Disk: func() bool {
			if f := jobs.Scanner.StorageOffline; f != nil && f() != "" {
				return false
			}
			// the folder may not be there yet, and then says nothing of its disk
			return os.MkdirAll(cfg.CleanedAudioDir, 0o755) == nil && spaceFor(cfg.CleanedAudioDir)
		}}
	// «Локальные аудиомодели»: off until the admin switches them on; the
	// helper beside the server (the images ship it) runs them
	audioModels := newAudioModels(ctx, database, cfg.DataDir, vocWorker.Kick)
	vocWorker.Models, vocWorker.Memory = audioModels, media.MemoryAvailable
	// the fit of the voice-overs «Найти озвучку…» placed beside their videos
	// (vofit), at the lowest priority; a release's own tracks (stage A) are
	// never measured
	fitWorker := &vofit.Worker{DB: database, FFmpeg: cfg.FFmpeg, Log: slog.Default(), Busy: segWorker.Busy,
		Fitted: vocWorker.Kick} // a fitted voice-over is cleaned like the file's own
	// in every build, whenever there is a database and ffmpeg: addons
	// queue the tracks they place (/api/addon-core/v1/voiceover/fit)
	runFit := fitRuns(database, cfg.FFmpeg)
	// the audiobooks' transcripts («Распознавание речи») and automatic
	// chapters (the AI helper's medium model), a piece at a time in the
	// background
	// the AI helper's model of a feature, asked when a task needs it (chans is
	// made below; a feature switched off on its page has none)
	modelFor := func(ctx context.Context, f channels.Feature, t channels.Tier) *channels.LLM {
		return chans.ModelFor(ctx, f, t)
	}
	transcripts := &transcript.Worker{DB: database, FFmpeg: cfg.FFmpeg, Log: slog.Default(), Busy: segWorker.Busy,
		STT: api.SpeechSource(database, settingsDefaults),
		LLM: chaptersModel(modelFor),
		Disk: func() bool {
			f := jobs.Scanner.StorageOffline
			return f == nil || f() == ""
		}}
	// the one queue of the heavy tasks above: each unit of their work waits
	// for its turn in it and stands still while Busy, the old library keeps
	// to its window, and what plays goes first. Here, before any worker runs
	// and before the API serves (newHeavy)
	queue, players := newHeavy(ctx, database, segWorker.Busy, progStore, func() {
		// a title newly playing: its previews and voice-overs are wanted
		// now, not when their workers next look
		trickWorker.Kick()
		vocWorker.Kick()
		fitWorker.Kick()
	})
	defer players.Close() // its look-ups end before the database closes
	queue.Watching = watching
	segWorker.Queue, trickWorker.Queue, loudWorker.Queue, vocWorker.Queue = queue, queue, queue, queue
	fitWorker.Queue, transcripts.Queue, optWorker.Queue = queue, queue, queue
	optSvc.Window = queue.Window
	// «ТВ-каналы»: one live encoder per watched channel, beside the HLS
	// sessions on the media disk; schedules kept 48 h ahead
	var live *channels.Live
	if cfg.ChannelsMax > 0 {
		live = &channels.Live{FFmpeg: cfg.FFmpeg, HW: hw, Accel: accel, Dir: filepath.Join(cfg.TranscodeDir, "live"), Max: cfg.ChannelsMax}
		defer live.Close()
	}
	chans = channels.New(database, live)
	chans.SetLanguage(metaLang)
	// channels of picked folders and the editor's folder browse
	chans.SetRoots(channels.LibraryRoots(append(jobs.Scanner.Roots(library.KindFolderMovies), jobs.Scanner.Roots(library.KindFolderSeries)...)...))
	chans.Probe = func(ctx context.Context, path string) (media.ProbeResult, error) {
		return media.Probe(ctx, cfg.FFprobe, path)
	}
	// intros and credits found after a schedule was built: the part of it
	// not on air yet is cut again
	segWorker.Changed = chans.SegmentsChanged
	// generated channels follow the library (new files need their
	// durations), vanished files leave the schedules; the workers that need
	// a file's probe (its duration, its streams) look for new work now
	jobs.AfterProbe = func(context.Context) {
		chans.Kick()
		segWorker.Kick() // new episodes and films
		trickWorker.Kick()
		loudWorker.Kick()  // new tracks, tags read again
		vocWorker.Kick()   // new films and episodes
		transcripts.Kick() // new audiobooks, their lengths known
		if runFit {
			fitWorker.Kick() // a video replaced: its voice-overs' fits are stale, fitted again now
		}
	}
	// the probe pass waits while playback reads the media disk (not for browsing)
	jobs.Idle = func() bool { return probeIdle(hls, playback) }
	// ongoing tracking: the marked titles' episode lists (TMDB) and where
	// each episode can be got; new ones go to the profiles that marked them
	trackStore := &tracking.Store{DB: database}
	trackSvc := newTrackingService(trackStore, repo, progStore, notifier, metaSrc.TMDB)
	ext.trackingHooks(trackSvc)
	// a probe pass knows the new files' resolutions: the library sources
	// get their quality and each episode its best file
	afterProbe := jobs.AfterProbe
	jobs.AfterProbe = func(ctx context.Context) {
		trackSvc.KickLibrary()
		afterProbe(ctx)
	}
	// external accounts (Shikimori lists into marks, local changes and
	// watched episodes pushed back) and the anime map they need
	// the other-language names of books (a Goodreads shelf in English, the
	// library's Russian editions), the AI helper's light model the last resort
	names := bookNames(database, metaSrc, bookNamesModel(modelFor), slog.Default())
	accts, err := newAccounts(ctx, database, trackStore, trackSvc, metaSrc.TMDB, repo, progStore, names, publicAddr.Get)
	if err != nil {
		return err
	}
	jobs.AfterScan = func(ctx context.Context) {
		// at startup and then as often as the scans: sessions nobody came back to
		if err := sessions.Purge(ctx); err != nil && ctx.Err() == nil {
			log.Printf("auth: purge sessions: %v", err)
		}
		// the addons that declare library.afterScan are told in the
		// background: a scan never waits for one (holds.Hooks is set below,
		// before the jobs run; no addons: nil)
		if holds != nil && holds.Hooks != nil {
			holds.Hooks.AfterScan(ctx)
		}
		// new episodes and titles for the letters (enriched by now)
		if err := notifier.Collect(ctx); err != nil && ctx.Err() == nil {
			log.Printf("notify: collect: %v", err)
		}
	}
	// the workers that need no probe look for new work: only after a scan
	// that found some (the rest are kicked by AfterProbe)
	jobs.AfterChange = func(context.Context) {
		// the library sources of the titles' episode guides follow the
		// library now, not at each title's next refresh
		trackSvc.KickLibrary()
		lyricsAuto.Kick() // new tracks first
		optWorker.Kick()  // the auto mode's new files
		repacker.Kick()
	}
	var genreNamer api.GenreNamer // a nil interface without a TMDB key, never a typed nil
	var translator api.Translator // likewise
	var related *tmdb.Related     // «Похожие» and «Коллекция»; nil without a key
	var artwork *tmdb.Photos      // posters and logos in the viewer's language
	if metaSrc.TMDB != nil {
		related = &tmdb.Related{Client: metaSrc.TMDB, DB: database}
		defer related.Close() // its background refreshes end before the database closes
		genreNamer = metaSrc.TMDB
		// item pages in a language other than «Язык метаданных»
		artwork = &tmdb.Photos{Client: metaSrc.TMDB, Images: images, Size: tmdb.ArtSize}
		tr := &tmdb.Translations{Client: metaSrc.TMDB, DB: database, Art: artwork}
		defer tr.Close() // before the database closes (defers run in reverse)
		translator = tr
	}
	// «Экранное время» of kid profiles: one counter for the web, Subsonic
	// and Jellyfin (the day is the server's, TZ)
	screenTime := screentime.New(database)
	togetherStore := &together.Store{DB: database}
	// the server's name on the home network, filled in by discovery (below)
	localName := &discovery.Status{}
	deps := api.Deps{
		Accel: accel, TranscodingDefaults: hwDefaults, LocalName: localName,
		ScreenTime: screenTime,
		// «Смотреть вместе»: its sessions and the voice service beside the server
		Together: togetherStore, TogetherRTC: cfg.TogetherRTCURL,
		Users: users, Sessions: sessions, Network: network, Throttle: throttle,
		MediaKeys: auth.NewMediaKeys(mkSecret, sessions),
		Library:   repo, Progress: progStore, Jobs: jobs, HLS: hls, Tracking: trackSvc,
		AudioTranscoder: audioTr, DeviceCopies: deviceCopies,
		Music: musicStore, ComicsCache: filepath.Join(cfg.DataDir, "comics-cache"),
		DataDir: cfg.DataDir, FFmpeg: cfg.FFmpeg, FFprobe: cfg.FFprobe, PublicURL: cfg.PublicURL, PublicAddress: publicAddr,
		MediaRoot: cfg.MediaRoot,
		Files:     fileSvc,
		Events:    bus,
		DB:        database, SettingsDefaults: settingsDefaults, ApplySettings: applySettings,
		Subtitles:    metaSrc.Subtitles,
		Genres:       genreNamer,
		Translations: translator,
		ServerID:     serverID,
		LibraryOnly:  cfg.LibraryOnly,
		Segments:     segWorker,
		Notify:       notifier,
		Trickplay:    trickWorker,
		Channels:     chans,
		IPTV:         cfg.IPTV,
		Accounts:     accts.routes,
		Voclean:      vocWorker,
		Dialogues:    vocWorker,
		AudioModels:  audioModels,
		Transcripts:  transcripts,
		Optimize:     optSvc,
		Heavy:        queue,
		Playing:      players,
		// «Задачи»: the background workers' progress
		Background: []api.BackgroundTask{
			{ID: "trickplay", Progress: trickWorker.Progress.Snapshot},
			{ID: "segments", Progress: segWorker.Progress.Snapshot},
			{ID: "loudness", Progress: loudWorker.Progress.Snapshot},
			{ID: "transcripts", Progress: transcripts.Progress.Snapshot},
			{ID: "optimize", Progress: optWorker.Progress.Snapshot},
		},
		// «Состояние → Сеть»: the services the server reaches out to
		NetTargets: netTargets(cfg),
		TMDBClient: metaSrc.TMDB,
		Storage: &api.StorageInfo{Env: envFolders, TranscodeDir: cfg.TranscodeDir, ConfigDir: cfg.DataDir,
			Private: []string{cfg.ImportDir, cfg.AddonsDir},
			Offline: storageOffline(cfg), Restart: restartFunc(restart),
			SetFlags: func(f library.FolderFlags) { folderFlags.Store(&f) }},
	}
	// «Обновления»: the latest public release of the server (its own
	// resolver: works with addons off too)
	if repo, err := addons.ParseRepoURL("https://" + version.Repo); err == nil {
		releases := &addons.Resolver{HTTP: &http.Client{Timeout: 15 * time.Second}}
		deps.CoreRelease = func(ctx context.Context) (string, string, error) { return releases.LatestTag(ctx, repo) }
		// the Android apps' latest release, for their «Доступно обновление»
		// (/api/about): the devices never ask GitHub themselves
		if appRepo, err := addons.ParseRepoURL("https://" + version.Repo + "-android"); err == nil {
			deps.AppRelease = func(ctx context.Context) (string, string, string, error) { return releases.LatestNotes(ctx, appRepo) }
		}
	}
	// external IPTV playlists and guides in «ТВ» (added by an admin);
	// their secrets sealed with the server's key
	seal, err := iptv.NewSealer(ctx, database)
	if err != nil {
		return err
	}
	extTV := &iptv.Service{Store: &iptv.Store{DB: database}, Channels: chans.Store, Fetch: iptv.NewFetcher(), Seal: seal,
		ScreenLimited: func(ctx context.Context, uid int64) bool {
			l, err := screenTime.Limits(ctx, uid)
			return err == nil && l.Any()
		}}
	deps.ExtIPTV = extTV
	// kids' requests: titles from TMDB, answered by the library; they are on
	// with the TMDB key, unless the admin turned «Запросы детей» off, in
	// both builds and with no addon at all
	deps.RequestsOpen = requestsSwitch.Open
	deps.TVRememberProfiles = tvSignIn.Remember
	if metaSrc.TMDB != nil {
		deps.Requests = api.TMDBRequests(metaSrc.TMDB, repo)
		deps.Titles = metaSrc.TMDB // the title page of one not in the library
		// an anime series' own seasons for the episode list; one map cache for the server
		deps.AnimeSeasons = &animeseason.Loader{TMDB: metaSrc.TMDB, Log: slog.Default().With("component", "animeseason")}
	}
	// an administrator's, and the addons' pages that ask (the SDK's
	// core.getDisk: a downloads page says when the disk is away)
	deps.DiskUsage = mon.Usage
	if related != nil { // never a typed nil in the interface
		deps.Related = related
		deps.Trailers = related
	}
	// «Франшизы»: TMDB collections, and Wikidata's facts for the AI helper
	if related != nil {
		var wiki channels.FranchiseFacts // never a typed nil in the interface
		if metaSrc.Wikidata != nil {
			wiki = metaSrc.Wikidata
		}
		chans.SetFranchiseSources(api.FranchiseTMDB(related), wiki)
	}
	// IMDb and Rotten Tomatoes ratings of title pages
	if rs := buildRatings(cfg, database, metaSrc.Wikidata, slog.Default()); rs != nil {
		deps.Ratings = rs
		if rs.IMDb != nil {
			rs.IMDb.Enabled = external.Gate(extsvc.IMDb)
			defer rs.IMDb.Close()
		}
	}
	// song words online (LRCLIB), while «Внешние сервисы» has them on
	if cfg.LRCLibURL != "" {
		deps.Lyrics = lyrics.NewAt(cfg.LRCLibURL, version.UserAgent)
		deps.Lyrics.Enabled = external.Gate(extsvc.Lyrics)
	}
	// a service turned on starts its work now: the franchises are worked
	// out again with Wikidata, the songs and episodes waiting are looked up
	deps.External = external
	deps.ExternalChanged = func(id extsvc.ID, on bool) {
		slog.Info("external service switched", "service", id, "on", on)
		switch id {
		case extsvc.Wikidata:
			chans.Franchises.Kick(true)
		case extsvc.Lyrics:
			if lyricsAuto != nil {
				lyricsAuto.Kick()
			}
		case extsvc.Segments:
			segWorker.Kick()
		}
	}
	// cast photos from the image cache (the enricher downloads them), and
	// posters and logos in the viewer's language
	if metaSrc.TMDB != nil {
		deps.CastPhotos = &tmdb.Photos{Client: metaSrc.TMDB, Images: images}
		deps.Artwork = artwork
	}
	mediaImport.Profiles = users
	// addons: separate programs the server installs and supervises; the
	// interface stays nil when they are off (a typed nil would mount routes)
	var addonMgr *addons.Manager
	if cfg.Addons {
		addonMgr = newAddonManager(cfg, database)
		addonMgr.SetPins(pins) // locked before the API serves
		addonMgr.Refs, addonMgr.Holds = holds.Refs, holds
		holds.Hooks = &addons.Hooks{T: addonMgr}
		// the addons' segments of the disk meter (disk.usage), walked with
		// the library's hardlinks and checked against the file roots
		fileSvc.Usage.Extra = holds.Hooks.DiskUsage
		if err := holds.Load(ctx); err != nil {
			return fmt.Errorf("addon holds: %w", err)
		}
		// «Отпустить» of the media optimizer: the addon keeping a file is
		// asked to let it go (files.release)
		optSvc.Release = optimizeReleaser{&addons.FileReleaser{Refs: holds.Refs, Holds: holds, Hooks: holds.Hooks}}
		deps.Addons = addonMgr
		deps.AddonRefs, deps.AddonHolds, deps.Images = addonMgr.Refs, holds, images
		deps.Metadata = addonMetadata(metaSrc)
		deps.AddonInputs = &addons.Inputs{Serving: addonMgr.Serving}
		// the addons' notification topics: of those installed and on (a
		// crashed one keeps its toggles); removing one forgets its own
		notifier.SetAddonTopics(addonNotifyTopics(addonMgr.Store))
		addonMgr.OnRemove = func(ctx context.Context, id string) {
			if err := notifier.DropAddon(ctx, id); err != nil {
				log.Printf("addons: %s: drop notifications: %v", id, err)
			}
		}
		deps.AddonHooks = holds.Hooks // play.progress of inputs, the addons' source kinds
		// «Переезд» lists what the addons' old services leave behind
		// (migrate.leftovers, kept 60 s) before the core's own
		mediaImport.ExtraLeftovers = holds.Hooks.MigrateLeftovers()
		// trailers inside the apps: fetched and served by an addon that
		// declares trailers.fetch; the core keeps none
		deps.TrailerAddons = &addons.Trailers{H: holds.Hooks}
		// a fit queued without the title's original language asks the
		// addons (voiceover.origLang); none answering: fitted without it
		fitWorker.OrigLang = api.AddonOrigLang(holds.Hooks)
		// ongoing tracking: the scan kinds of the addons on and running,
		// asked for again every round, after the core's own scanners
		trackSvc.SetScanners(holds.Hooks.Scanners)
		// the titles the addons track beside the marks (tracking.titles),
		// and their profiles' watch states (tracking.watched)
		trackStore.ExtraTracked = holds.Hooks.ExtraTracked(func(ctx context.Context, kind string, tmdbID int64, name, poster string) (int64, error) {
			t, err := trackStore.EnsureTitle(ctx, kind, tmdbID, name, poster)
			return t.ID, err
		})
		trackSvc.Watched = append(trackSvc.Watched, holds.Hooks.Watched())
		trackSvc.WatchStates = append(trackSvc.WatchStates, holds.Hooks.WatchStates())
		// a letter about a new episode goes only to a profile that may
		// open one of its new sources (the feed's rule: the library's
		// kind, and the scan kinds of the addons it has access to)
		trackSvc.SourceKinds = func(ctx context.Context, id int64) (map[string]bool, error) {
			u, err := users.Get(ctx, id)
			if err != nil {
				return nil, err
			}
			k := map[string]bool{"library": true}
			for _, a := range holds.Hooks.ScanKinds(u) {
				k[a] = true
			}
			return k, nil
		}
		// the profiles an addon names for a title's new episodes
		// (notify.interest), beside those who marked it
		notifier.Interest = append(notifier.Interest, holds.Hooks.Interest())
		// a restarted, stopped or crashed addon's hooks are no longer down
		addonMgr.Sup.OnStatus(holds.Hooks.StatusChanged)
		// an addon that stays down for ten minutes is the admins' news (the
		// «Состояние сервера» push topic)
		addonMgr.Sup.OnStatus(addonDownStatus(&notify.AddonWatch{Fire: func(id string) {
			name := id
			if in, err := addonMgr.Store.Get(ctx, id); err == nil {
				name = addonDisplayName(in)
			}
			if err := notifier.ServerProblem(ctx, "addon:"+id, name); err != nil && ctx.Err() == nil {
				log.Printf("addons: %s: tell the admins it is down: %v", id, err)
			}
		}}))
		// ffmpeg and ffprobe read inputs only through the loopback relay
		if deps.InputBase = inputLoopbackBase(cfg.Listen); deps.InputBase == "" {
			log.Printf("addon inputs cannot play: VAULT_LISTEN is not reachable on loopback")
		}
		tok, err := newInputToken()
		if err != nil {
			return fmt.Errorf("addon input token: %w", err)
		}
		deps.InputToken = tok
	}
	deps.MediaImport = mediaImport
	if runFit {
		deps.VoiceOverFit = fitWorker // /voiceover/fit queues tracks and kicks it
		deps.Background = append(deps.Background, api.BackgroundTask{ID: "vofit", Progress: fitWorker.Progress.Snapshot})
	}
	// the albums an import lacks: an addon's (import.services, imports)
	// while one is on, else the library alone; set once, before Run
	setImportQueue(playlists, repo, addonMgr)
	// the sign-ins, a Takeout's naming and the review's search: the
	// addons' import.* hooks (none with addons off)
	setImportHooks(playlists, deps.AddonHooks)
	deps.PlaylistImport = playlists
	if err := ext.apiDeps(&deps, users); err != nil {
		return err
	}
	if addonMgr != nil && chans.Extras == nil {
		// «ТВ» channels' titles outside the library from an addon
		// (channels.*), read by ffmpeg through the core's loopback relay;
		// an in-core implementation set above wins
		relay := addons.NewRelay(addonMgr.Serving, func() int { return relayPort(deps.InputBase) })
		x := addons.NewChannelExtras(holds.Hooks, addonMgr.Sup, relay)
		x.Users, x.Library = users.Get, repo
		chans.SetExtras(x)
		deps.AddonRelay = relay
	}
	if addonMgr != nil && metaSrc.TMDB != nil && chans.Fetcher == nil {
		// «ТВ» channels with fetching: an addon downloads their programmes
		// before they air (channels.fetch); after airing the core removes
		// them as an admin's delete does, then empties them from the
		// trash (a cycle that only moved files to the trash would fill
		// the disk all the same)
		var remove func(ctx context.Context, id int64) error
		if fileSvc.Items != nil {
			remove = func(ctx context.Context, id int64) error {
				res, err := fileSvc.Items.Delete(ctx, id, 0)
				for _, t := range res.Trashed {
					if derr := fileSvc.Ops.Delete(ctx, t.ID); derr != nil {
						log.Printf("channels: emptying %q from the trash: %v", t.Path, derr)
					}
				}
				return err
			}
		}
		chans.SetFetch(&addons.ChannelFetcher{H: holds.Hooks}, channels.TMDBFetchCatalog{C: metaSrc.TMDB}, remove)
	}
	if deps.Requests != nil {
		notifier.RequestsOpen = deps.RequestsOpen // «Запросы» in the letters wherever requests are open
	}
	// an admin's badge counts the requests waiting, as «Запросы» does
	notifier.PendingRequests = api.PendingRequests(database, deps.Requests)
	webAPI, player := api.NewRouterWithPlayer(deps)
	subsonicAPI := &subsonic.Server{Users: users, Library: repo, Music: musicStore, Network: network, Throttle: throttle,
		Version: version.Version, ImageDir: filepath.Join(cfg.DataDir, "images"),
		Audio: audioserve.Deps{
			Transcoder: audioTr, // the same 4 slots as the web player
			IsRemote:   func(r *http.Request) bool { return !network.IsTrusted(r) },
			RemoteKbps: func(ctx context.Context) int {
				s, err := api.LoadAppSettings(ctx, database, settingsDefaults)
				if err != nil {
					log.Printf("subsonic: settings for remote music: %v", err)
				}
				return s.RemoteMusicKbps()
			},
		}}
	opdsCatalog := &opds.Handler{Library: repo, Users: users, Network: network, Throttle: throttle,
		ImageDir: filepath.Join(cfg.DataDir, "images"), ScreenTime: screenTime}
	// Swiftfin and Infuse: the Jellyfin API, on the main listener (known
	// path prefixes, e.g. behind the proxy) and on a listener of its own at
	// the port those apps expect (VAULT_JELLYFIN_LISTEN, "off": none).
	jellyfinServer := &jellyfin.Server{Users: users, Tokens: auth.NewAppTokens(database), Network: network, Throttle: throttle,
		DB: database, Version: cfg.JellyfinVersion, Log: slog.Default(),
		Library: repo, Progress: progStore, ImageDir: filepath.Join(cfg.DataDir, "images"), DataDir: cfg.DataDir}
	if related != nil {
		jellyfinServer.Similar = related
	}
	if player != nil {
		jellyfinServer.Player = player // playback through the web player's HLS sessions and subtitle jobs
	}
	jellyfinServer.Activity = playback // its media reads, counted once authorised
	jellyfinServer.ScreenTime = screenTime
	subsonicAPI.ScreenTime = screenTime
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           trackPlayback(trackBrowsing(buildMux(webAPI, subsonicAPI, opdsCatalog, jellyfinServer), browsing), playback),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute, // the Jellyfin listener below takes it too
	}
	// Open /api/events streams (one per tab) end when shutdown starts;
	// otherwise Shutdown waits for them until its timeout.
	srv.RegisterOnShutdown(bus.Close)
	servers := []*http.Server{srv}
	if cfg.JellyfinListen != "off" {
		servers = append(servers, &http.Server{
			Addr:              cfg.JellyfinListen,
			Handler:           trackPlayback(gzipJellyfin(jellyfinServer), playback),
			ReadHeaderTimeout: srv.ReadHeaderTimeout, // the same timeouts as the main listener
			ReadTimeout:       srv.ReadTimeout,
			WriteTimeout:      srv.WriteTimeout,
			IdleTimeout:       srv.IdleTimeout,
		})
	}

	var wg sync.WaitGroup
	// the media disk filling up is the admins' news (the «Состояние сервера»
	// push topic); subscribed before the monitor's first check
	diskEvents, stopDiskEvents := bus.Subscribe(func(typ string) bool { return typ == events.DiskWarning })
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer stopDiskEvents()
		for {
			select {
			case <-ctx.Done():
				return
			case e, ok := <-diskEvents:
				if !ok {
					return
				}
				u, isUsage := e.Data.(disk.Usage)
				if !isUsage {
					continue
				}
				if kind, subject, ok := notify.DiskProblem(u); ok {
					if err := notifier.ServerProblem(ctx, kind, subject); err != nil && ctx.Err() == nil {
						log.Printf("notify: disk %s: %v", kind, err)
					}
				}
			}
		}
	}()
	// the query planner's statistics follow the library as it grows
	wg.Add(1)
	go func() { defer wg.Done(); db.OptimizeEvery(ctx, database, 6*time.Hour) }()
	wg.Add(1)
	go func() { defer wg.Done(); jobs.Run(ctx) }()
	wg.Add(1)
	go func() { defer wg.Done(); chans.Run(ctx, 10*time.Minute) }()
	wg.Add(1)
	go func() { defer wg.Done(); extTV.Run(ctx) }()
	if !cfg.LibraryOnly {
		wg.Add(1)
		go func() { defer wg.Done(); mon.Run(ctx, 30*time.Second) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); repacker.Run(ctx) }()
	wg.Add(1)
	go func() { defer wg.Done(); optWorker.Run(ctx) }()
	if lyricsAuto != nil {
		wg.Add(1)
		go func() { defer wg.Done(); lyricsAuto.Run(ctx) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); segWorker.Run(ctx) }()
	// «Смотреть вместе»: sessions nobody is in end, old invitations go; a
	// server without the voice service has none and starts nothing
	if cfg.TogetherRTCURL != "" {
		// and whoever is no longer in the voice room (an app closed without
		// leaving) is let go
		presence, err := api.NewTogetherPresence(ctx, database, users, cfg.TogetherRTCURL)
		if err != nil {
			log.Printf("together presence: %v", err)
		}
		wg.Add(1)
		go func() { defer wg.Done(); api.RunTogetherSweep(ctx, togetherStore, bus, presence, 30*time.Second) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); notifier.Run(ctx) }()
	// push: a relay's phones and the poll apps' outbox (with neither,
	// a round costs one query)
	wg.Add(1)
	go func() { defer wg.Done(); notifier.RunPush(ctx) }()
	// a request made or answered changes the admins' badge
	requestEvents, stopRequestEvents := bus.Subscribe(func(typ string) bool { return typ == events.RequestChanged })
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer stopRequestEvents()
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-requestEvents:
				if !ok {
					return
				}
				notifier.RequestsChanged(ctx)
			}
		}
	}()
	// Telegram: asks for the bot's messages (a profile linking its chat)
	// while a token is set; idle otherwise
	wg.Add(1)
	go func() { defer wg.Done(); notifier.RunTelegram(ctx) }()
	// Telegram at once: the invitations to watch together, a kid's request
	// waiting, trouble with the server (a round without a bot costs one read)
	wg.Add(1)
	go func() { defer wg.Done(); notifier.RunTelegramInstant(ctx) }()
	if trackSvc.Skeleton != nil { // episode lists need TMDB
		wg.Add(1)
		go func() { defer wg.Done(); trackSvc.Run(ctx) }()
		wg.Add(1)
		go func() { defer wg.Done(); trackSvc.RunLibrarySync(ctx) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); trickWorker.Run(ctx) }()
	wg.Add(1)
	go func() { defer wg.Done(); loudWorker.Run(ctx) }()
	wg.Add(1)
	go func() { defer wg.Done(); vocWorker.Run(ctx) }()
	wg.Add(1)
	go func() { defer wg.Done(); transcripts.Run(ctx) }()
	if runFit {
		wg.Add(1)
		go func() { defer wg.Done(); fitWorker.Run(ctx) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); playlists.Run(ctx) }() // (the sources build's loops start below, not this one)
	accts.start(ctx, &wg)
	ext.start(ctx, &wg)
	// the apps find this server on the home network (VAULT_DISCOVERY, VAULT_MDNS, VAULT_DISCOVERY_PORT)
	wg.Add(1)
	go func() { defer wg.Done(); runDiscovery(ctx, cfg, serverID, localName) }()

	errc := make(chan error, len(servers))
	stopAddons := func() {
		if addonMgr != nil {
			addonMgr.Sup.StopAll()
		}
	}
	for i, s := range servers {
		if i == 0 {
			log.Printf("%s %s listening on %s (hw: %s)", serverName, version.Version, s.Addr, accel.Mode())
		}
		// the Jellyfin listener is optional: a port it cannot open (taken
		// by a Jellyfin still running) never stops Vault
		go runListener(s, i > 0, errc)
	}
	if addonMgr != nil {
		// the server never waits for an addon: the pins first (a failed
		// one is logged and that addon stays stopped), then the others
		go func() {
			for _, err := range addonMgr.Boot(ctx, pins) {
				log.Printf("addons: pin %v", err)
			}
		}()
		// «Обновлять расширения автоматически»: newer releases installed by
		// the server itself, only while nothing plays
		auto := &addons.AutoUpdate{M: addonMgr,
			On: func(ctx context.Context) bool {
				s, err := api.LoadAppSettings(ctx, database, settingsDefaults)
				if err != nil {
					log.Printf("addons: auto-update: settings: %v", err)
				}
				return err == nil && s.AddonsAutoUpdate
			},
			Playing: func() bool { return watching() || len(players.Items()) > 0 },
			Updated: func(ctx context.Context, in addons.Installed, _ string) {
				if err := notifier.AddonUpdated(ctx, in.ID, addonDisplayName(in), in.Version); err != nil && ctx.Err() == nil {
					log.Printf("addons: %s: tell the admins of the update: %v", in.ID, err)
				}
			}}
		go auto.Run(ctx)
	}

	select {
	case err = <-errc:
		stop() // a server failed to start or died: stop the jobs and the other listener too
		for _, s := range servers {
			s.Close()
		}
		stopAddons()
	case <-ctx.Done():
		// Docker gives 30 s (stop_grace_period): ffmpeg first (a few
		// seconds at most, nothing to save), then 5 s for open requests,
		// then the jobs (and the sources build's own work).
		log.Printf("shutting down")
		hls.Close()
		deviceCopies.Close()
		err = shutdownAll(servers, 5*time.Second)
		stopAddons()
	}
	hls.Close() // (again, after a failed start) kill ffmpeg before the jobs and the db
	deviceCopies.Close()
	wg.Wait()  // the jobs (and the sources build's loops) end with ctx
	ext.wait() // the sources build's background work saves and stops
	mediaImport.Wait()
	// the import's background reads end with ctx too: a read a shutdown
	// cut short fails its job, written before the database closes
	playlists.WaitReads()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	if err == nil && restart.requested() {
		return errRestart
	}
	return err
}

// runListener serves s and reports its end on errc. An optional listener
// (the Jellyfin port) that fails is logged and left off instead: Vault
// and its main listener go on (the Jellyfin API stays on the main
// listener's known paths).
func runListener(s *http.Server, optional bool, errc chan<- error) {
	ln, err := net.Listen("tcp", s.Addr)
	if err != nil {
		if optional {
			log.Printf("jellyfin API: cannot listen on %s, continuing without that listener: %v", s.Addr, err)
			return
		}
		errc <- err
		return
	}
	if optional {
		log.Printf("jellyfin API listening on %s", s.Addr)
	}
	err = s.Serve(ln)
	if optional && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("jellyfin API: listener %s stopped, continuing without it: %v", s.Addr, err)
		return
	}
	errc <- err
}

// shutdownAll stops the listeners together, giving open requests up to
// grace; long-lived video streams past it are cut (still a normal stop).
func shutdownAll(servers []*http.Server, grace time.Duration) error {
	sctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.Shutdown(sctx)
			if errors.Is(err, context.DeadlineExceeded) {
				log.Printf("shutdown %s: timed out waiting for active streams, closing them", s.Addr)
				if cerr := s.Close(); cerr != nil {
					log.Printf("shutdown: close: %v", cerr)
				}
				err = nil
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// --- external accounts: the one place internal/accounts and
// internal/animemap meet the core (adapters over tracking and TMDB) ---

const defaultAnimeMapURL = "https://raw.githubusercontent.com/Fribb/anime-lists/master/anime-list-mini.json"

// accountsWiring is what the server gets from the accounts packages: the
// HTTP routes and the background loops.
type accountsWiring struct {
	routes api.AccountRoutes
	start  func(ctx context.Context, wg *sync.WaitGroup)
}

// newTrackingService is ongoing tracking over the library (its scanner and
// watched states); the editions' hooks and the addons add more.
func newTrackingService(st *tracking.Store, repo *library.Repo, prog *progress.Store, n tracking.Notifier, tm *tmdb.Client) *tracking.Service {
	s := &tracking.Service{Store: st, Scanners: []tracking.Scanner{tracking.NewLibraryScanner(repo)},
		Notify: n, Interest: st.Interested, Log: slog.Default().With("component", "tracking"),
		Watched:     []tracking.WatchedFunc{tracking.LibraryWatched(repo, prog)},
		WatchStates: []tracking.WatchStateFunc{tracking.LibraryWatchState(repo, prog)}}
	if tm != nil {
		s.Skeleton = tracking.NewTMDBSkeleton(tm)
	}
	// a letter about a title off the library links to its page
	// (/title/:kind/:tmdbId, GET /api/title/…)
	s.TitlePath = func(t tracking.Title) string {
		return "/title/" + t.Kind + "/" + strconv.FormatInt(t.TMDBID, 10)
	}
	return s
}

// skipManaged wraps a watched-change hook so that a device's managed
// account («Отдельная история на этом устройстве») reaches no linked
// account: its marks are the device's, not the person's (a failed lookup
// posts nothing either).
func skipManaged(users *auth.Store, f func(ctx context.Context, uid, itemID int64)) func(ctx context.Context, uid, itemID int64) {
	return func(ctx context.Context, uid, itemID int64) {
		if managed, err := users.IsManaged(ctx, uid); err != nil || managed {
			return
		}
		f(ctx, uid, itemID)
	}
}

// newAccounts builds the anime map, the Shikimori sync (pull, outbox push,
// OAuth) and its routes, the MyShows puller (read only, hourly, under the
// Shikimori sync's per-profile lock), the Goodreads shelves (read only: the
// public shelf widget and the profile's export), and subscribes the sync to the
// tracking store's mark changes and the progress store's watched changes.
func newAccounts(ctx context.Context, database *sql.DB, trackStore *tracking.Store, trackSvc *tracking.Service, tm *tmdb.Client,
	repo *library.Repo, prog *progress.Store, names *booknames.Resolver, publicURL func() string) (*accountsWiring, error) {
	keyHex, err := auth.LoadOrCreateSetting(ctx, database, "accounts_token_key", 32)
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(keyHex)
	if err != nil || len(key) != 32 {
		return nil, errors.New("accounts token key: malformed setting")
	}
	log := slog.Default().With("component", "accounts")
	amap := &animemap.Map{DB: database, URL: cmp.Or(os.Getenv("VAULT_ANIME_MAP_URL"), defaultAnimeMapURL),
		Log: slog.Default().With("component", "animemap")}
	if tm != nil {
		amap.Search = tmdbAnimeSearch{tm}
	}
	shiki := shikimoriAccount{shikimori.New(cmp.Or(os.Getenv("VAULT_SHIKIMORI_URL"), shikimori.DefaultBase), nil)}
	store := &accounts.Store{DB: database, Key: key}
	syncer := &accounts.Syncer{Accounts: store, Tracking: accountTracker{trackStore},
		Remote: shikimoriRemote{shiki.c}, Map: amap, Kick: trackSvc.Kick, Log: log, Writer: shiki,
		OAuth: &accounts.OAuth{Store: store, PublicURLOf: publicURL,
			EnvClientID: os.Getenv("VAULT_SHIKIMORI_CLIENT_ID"), EnvClientSecret: os.Getenv("VAULT_SHIKIMORI_CLIENT_SECRET")},
		Watched: func(ctx context.Context, uid int64, ref accounts.TitleRef) (map[[2]int]bool, error) {
			w := trackSvc.WatchedBy()
			t, ok, err := trackStore.TitleByID(ctx, ref.ID)
			if w == nil || err != nil || !ok {
				return nil, err
			}
			return w(ctx, uid, t)
		},
		Episodes: func(ctx context.Context, titleID int64) ([]accounts.Episode, error) {
			eps, err := trackStore.Episodes(ctx, titleID)
			out := make([]accounts.Episode, 0, len(eps))
			for _, e := range eps {
				out = append(out, accounts.Episode{Season: e.Season, Number: e.Number, AirDate: e.AirDate})
			}
			return out, err
		}}
	syncer.Push = syncer.PushOne
	trackStore.OnMarkChanged = syncer.MarkChanged
	// what the linked lists say was watched leaves «Вышло новое» too
	trackSvc.WatchedElsewhere = append(trackSvc.WatchedElsewhere, func(ctx context.Context, uid int64, t tracking.Title) (map[[2]int]bool, error) {
		return syncer.RemoteWatched(ctx, uid, accountTitle(t), "")
	})
	prog.OnWatchedChange = skipManaged(auth.NewStore(database), func(ctx context.Context, uid, itemID int64) {
		if tid, ok := trackedTitleOfItem(ctx, repo, trackStore, itemID); ok {
			syncer.EpisodesChanged(ctx, uid, tid)
		}
	})
	acctAPI := &accounts.API{Sync: syncer, Account: shiki, Log: log, Localize: i18n.Localize,
		Viewer: func(r *http.Request) (accounts.Viewer, bool) {
			u, ok := auth.UserFrom(r.Context())
			return accounts.Viewer{ID: u.ID, IsKid: u.IsKid, IsAdmin: u.IsAdmin}, ok
		}}
	var mshows *myshows.Puller
	if tm != nil {
		msc := myshows.New(cmp.Or(os.Getenv("VAULT_MYSHOWS_URL"), myshows.DefaultBase), nil)
		mshows = &myshows.Puller{Accounts: store, Tracker: accountTracker{trackStore}, Remote: msc,
			Map: &myshows.Mapper{DB: database, Client: msc, Find: tmdbIMDbFind(tm)}, Kick: trackSvc.Kick,
			EpisodesChanged: syncer.EpisodesChanged, Lock: syncer.UserLock, Runs: syncer.Runs(), Log: log.With("provider", myshows.Provider)}
		acctAPI.MyShows = myShowsAccount{p: mshows, c: msc}
	}
	// Goodreads needs the library and the progress store, and the books'
	// other names (nil: titles as Goodreads writes them only)
	reads := &goodreads.Service{Accounts: store, Library: repo, Progress: prog,
		Remote: goodreads.NewWidget(os.Getenv("VAULT_GOODREADS_URL"), nil), Runs: syncer.Runs(), Log: log.With("provider", goodreads.Provider)}
	if names != nil {
		reads.Names = names
	}
	acctAPI.Goodreads = goodreads.Account{S: reads}
	return &accountsWiring{routes: api.AccountRoutes{API: acctAPI.Routes, Browser: acctAPI.BrowserRoutes}, start: func(ctx context.Context, wg *sync.WaitGroup) {
		wg.Add(3)
		go func() { defer wg.Done(); amap.Run(ctx) }()
		go func() { defer wg.Done(); syncer.Run(ctx) }()
		go func() { defer wg.Done(); reads.Run(ctx) }()
		if mshows != nil {
			// without TMDB no show maps (and misses would be cached)
			wg.Add(1)
			go func() { defer wg.Done(); mshows.Run(ctx) }()
		}
	}}, nil
}

// trackedTitleOfItem is the tracked title of a library movie or episode
// (its series), if one is tracked.
func trackedTitleOfItem(ctx context.Context, repo *library.Repo, st *tracking.Store, itemID int64) (int64, bool) {
	it, err := repo.Item(ctx, itemID)
	if err != nil {
		return 0, false
	}
	kind := "movie"
	if it.Kind == library.KindEpisode {
		season, err := repo.Item(ctx, it.ParentID)
		if err != nil {
			return 0, false
		}
		if it, err = repo.Item(ctx, season.ParentID); err != nil || it.Kind != library.KindSeries {
			return 0, false
		}
		kind = "series"
	} else if it.Kind != library.KindMovie {
		return 0, false
	}
	if it.TmdbID == 0 {
		return 0, false
	}
	t, ok, err := st.TitleByTMDB(ctx, kind, it.TmdbID)
	return t.ID, err == nil && ok
}

// accountTracker is accounts.Tracker over the tracking store.
type accountTracker struct{ st *tracking.Store }

func accountTitle(t tracking.Title) accounts.TitleRef {
	r := accounts.TitleRef{ID: t.ID, Kind: t.Kind, TMDBID: t.TMDBID}
	if t.ShikimoriID != nil {
		r.ShikimoriID = *t.ShikimoriID
	}
	return r
}

func (a accountTracker) EnsureTitle(ctx context.Context, kind string, tmdbID int64, name string) (accounts.TitleRef, error) {
	t, err := a.st.EnsureTitle(ctx, kind, tmdbID, name, "")
	return accountTitle(t), err
}

func (a accountTracker) Title(ctx context.Context, id int64) (accounts.TitleRef, bool, error) {
	t, ok, err := a.st.TitleByID(ctx, id)
	return accountTitle(t), ok, err
}

func (a accountTracker) SetShikimoriID(ctx context.Context, titleID, shikimoriID, anidbID int64) error {
	var an *int64
	if anidbID > 0 {
		an = &anidbID
	}
	return a.st.SetExternalIDs(ctx, titleID, &shikimoriID, nil, an)
}

func (a accountTracker) Marks(ctx context.Context, uid int64) ([]accounts.Mark, error) {
	ms, err := a.st.Marks(ctx, uid)
	out := make([]accounts.Mark, 0, len(ms))
	for _, m := range ms {
		out = append(out, accountMark(m))
	}
	return out, err
}

func accountMark(m tracking.Mark) accounts.Mark {
	return accounts.Mark{UserID: m.UserID, TitleID: m.TitleID, State: string(m.State), Score: m.Score,
		UpdatedAt: m.UpdatedAt, Origin: m.Origin}
}

func (a accountTracker) Mark(ctx context.Context, uid, titleID int64) (accounts.Mark, bool, error) {
	m, ok, err := a.st.Mark(ctx, uid, titleID)
	return accountMark(m), ok, err
}

func (a accountTracker) SetMark(ctx context.Context, m accounts.Mark) error {
	return a.st.SetMark(ctx, tracking.Mark{UserID: m.UserID, TitleID: m.TitleID, State: tracking.MarkState(m.State),
		Score: m.Score, UpdatedAt: m.UpdatedAt, Origin: m.Origin})
}

func (a accountTracker) DeleteMark(ctx context.Context, uid, titleID int64, origin string) error {
	return a.st.DeleteMarkFrom(ctx, uid, titleID, origin)
}

// tmdbIMDbFind looks an IMDb id up on TMDB for the MyShows map: a show
// first, else a movie.
func tmdbIMDbFind(tm *tmdb.Client) myshows.FindFunc {
	return func(ctx context.Context, imdb string) (int64, string, bool, error) {
		for _, kind := range []string{"series", "movie"} {
			id, err := tm.Find(ctx, kind, "imdb_id", imdb)
			if err == nil {
				return int64(id), kind, true, nil
			}
			if !errors.Is(err, tmdb.ErrNotFound) {
				return 0, "", false, err
			}
		}
		return 0, "", false, nil
	}
}

// shikimoriRemote is accounts.Remote over the Shikimori client.
type shikimoriRemote struct{ c *shikimori.Client }

func (r shikimoriRemote) AnimeRates(ctx context.Context, userID int64, access string) ([]accounts.RemoteRate, error) {
	rs, err := r.c.AnimeRates(ctx, userID, access)
	switch {
	case errors.Is(err, shikimori.ErrUnauthorized):
		return nil, accounts.ErrRemoteUnauthorized
	case errors.Is(err, shikimori.ErrForbidden):
		return nil, accounts.ErrRemoteForbidden
	case errors.Is(err, shikimori.ErrNotFound):
		return nil, accounts.ErrRemoteNotFound
	case err != nil:
		return nil, err
	}
	out := make([]accounts.RemoteRate, 0, len(rs))
	for _, x := range rs {
		out = append(out, accounts.RemoteRate{ID: x.ID, Status: x.Status, Score: x.Score, Episodes: x.Episodes, UpdatedAt: x.UpdatedAt,
			Anime: accounts.RemoteAnime{ID: x.Anime.ID, Name: x.Anime.Name, Russian: x.Anime.Russian, Kind: x.Anime.Kind, AiredOn: x.Anime.AiredOn,
				Episodes: x.Anime.Episodes, Status: x.Anime.Status}})
	}
	return out, nil
}

// shikimoriAccount is accounts.Account and accounts.Writer over the
// Shikimori client (the OAuth client of each call from accounts.OAuth).
type shikimoriAccount struct{ c *shikimori.Client }

// accountErr maps the client's errors to the accounts package's.
func accountErr(err error) error {
	switch {
	case errors.Is(err, shikimori.ErrUnauthorized):
		return accounts.ErrRemoteUnauthorized
	case errors.Is(err, shikimori.ErrNotFound):
		return accounts.ErrRemoteNotFound
	}
	return err
}

func (s shikimoriAccount) with(c accounts.OAuthClient) *shikimori.Client {
	cl := *s.c
	cl.ClientID, cl.ClientSecret, cl.RedirectURI = c.ID, c.Secret, c.RedirectURI
	return &cl
}

func (s shikimoriAccount) UserByNick(ctx context.Context, nick string) (accounts.RemoteUser, error) {
	u, err := s.c.UserByNick(ctx, nick)
	return accounts.RemoteUser{ID: u.ID, Nickname: u.Nickname}, accountErr(err)
}

func (s shikimoriAccount) AuthorizeURL(c accounts.OAuthClient, state string) string {
	return s.with(c).AuthorizeURL(state)
}

func (s shikimoriAccount) Exchange(ctx context.Context, c accounts.OAuthClient, code string) (accounts.Tokens, error) {
	t, err := s.with(c).Exchange(ctx, code)
	return t, accountErr(err)
}

func (s shikimoriAccount) Whoami(ctx context.Context, access string) (accounts.RemoteUser, error) {
	u, err := s.c.Whoami(ctx, access)
	return accounts.RemoteUser{ID: u.ID, Nickname: u.Nickname}, accountErr(err)
}

func (s shikimoriAccount) Refresh(ctx context.Context, c accounts.OAuthClient, refresh string) (accounts.Tokens, error) {
	t, err := s.with(c).Refresh(ctx, refresh)
	return t, accountErr(err)
}

func rateInput(w accounts.RateWrite) shikimori.RateInput {
	return shikimori.RateInput{Status: w.Status, Score: w.Score, Episodes: w.Episodes}
}

func (s shikimoriAccount) CreateRate(ctx context.Context, access string, userID, animeID int64, w accounts.RateWrite) (accounts.RateWritten, error) {
	r, err := s.c.CreateRate(ctx, access, userID, animeID, rateInput(w))
	return accounts.RateWritten{ID: r.ID, UpdatedAt: r.UpdatedAt}, accountErr(err)
}

func (s shikimoriAccount) UpdateRate(ctx context.Context, access string, rateID int64, w accounts.RateWrite) (accounts.RateWritten, error) {
	r, err := s.c.UpdateRate(ctx, access, rateID, rateInput(w))
	return accounts.RateWritten{ID: r.ID, UpdatedAt: r.UpdatedAt}, accountErr(err)
}

func (s shikimoriAccount) DeleteRate(ctx context.Context, access string, rateID int64) error {
	return accountErr(s.c.DeleteRate(ctx, access, rateID))
}

func (s shikimoriAccount) AnimeEpisodes(ctx context.Context, animeID int64) (int, error) {
	a, err := s.c.Anime(ctx, animeID)
	return a.Episodes, accountErr(err)
}

func (s shikimoriAccount) RateUpdatedAt(ctx context.Context, access string, rateID int64) (time.Time, error) {
	r, err := s.c.UserRate(ctx, access, rateID)
	return r.UpdatedAt, accountErr(err)
}

// tmdbAnimeSearch is animemap.Searcher over the TMDB client.
type tmdbAnimeSearch struct{ c *tmdb.Client }

const tmdbGenreAnimation = 16

func animeCandidates(rs []tmdb.Result) []animemap.Candidate {
	out := make([]animemap.Candidate, 0, len(rs))
	for _, r := range rs {
		out = append(out, animemap.Candidate{TMDBID: int64(r.ID), Name: r.Title, OriginalName: r.OriginalTitle, Year: r.Year,
			Animation: slices.Contains(r.GenreIDs, tmdbGenreAnimation), OriginalLanguage: r.OriginalLanguage})
	}
	return out
}

func (s tmdbAnimeSearch) SearchTV(ctx context.Context, q string, year int) ([]animemap.Candidate, error) {
	rs, err := s.c.SearchTV(ctx, q, year)
	return animeCandidates(rs), err
}

func (s tmdbAnimeSearch) SearchMovie(ctx context.Context, q string, year int) ([]animemap.Candidate, error) {
	rs, err := s.c.SearchMovie(ctx, q, year)
	return animeCandidates(rs), err
}

// addonPins reads VAULT_ADDONS_PIN. A malformed one, or a pin while
// VAULT_ADDONS=off, is an error: the server does not start.
func addonPins(cfg config.Config) ([]addons.Pin, error) {
	pins, err := addons.ParsePins(cfg.AddonsPin)
	if err != nil {
		return nil, fmt.Errorf("VAULT_ADDONS_PIN: %w", err)
	}
	if len(pins) > 0 && !cfg.Addons {
		return nil, fmt.Errorf("VAULT_ADDONS_PIN is set but VAULT_ADDONS=off")
	}
	return pins, nil
}

// newAddonManager builds the addon manager: the catalog in the database,
// the processes under cfg.AddonsDir.
func newAddonManager(cfg config.Config, database *sql.DB) *addons.Manager {
	m := &addons.Manager{
		Store:    &addons.Store{DB: database},
		Resolver: &addons.Resolver{},
		Refs:     &addons.RefStore{DB: database},
		Dev:      cfg.AddonsDev,
		Sup: &addons.Supervisor{
			Dir:     cfg.AddonsDir,
			CoreURL: cfg.AddonsCoreURL(),
			Locale:  i18n.Default,

			AcceptUnsigned: cfg.AddonsAcceptUnsigned,
		},
	}
	m.Sup.Mint = m.Mint
	return m
}

// addonDownStatus feeds w with the supervisor's statuses: a crash starts the
// ten minutes of an addon, running (or stopped, or not fitting this server)
// ends them; a restart under way (starting) leaves them running, so an
// addon that crashes again and again is told too.
func addonDownStatus(w *notify.AddonWatch) func(id string, st addons.Status) {
	return func(id string, st addons.Status) {
		switch st {
		case addons.StatusCrashed:
			w.Crashed(id)
		case addons.StatusStarting:
			// coming up, not up yet: the ten minutes go on
		default:
			w.Up(id)
		}
	}
}

// addonDisplayName is the name of an installed addon in the server's own
// language (Russian), else in English, else its id.
func addonDisplayName(in addons.Installed) string {
	return cmp.Or(in.Manifest.Name.RU, in.Manifest.Name.EN, in.ID)
}

// addonNotifyTopics lists the notify topics of the addons installed and on.
func addonNotifyTopics(store *addons.Store) notify.AddonTopics {
	return func(ctx context.Context) []notify.AddonTopic {
		list, err := store.List(ctx)
		if err != nil {
			log.Printf("addons: notify topics: %v", err)
			return nil
		}
		return notifyTopicsOf(list)
	}
}

// notifyTopicsOf are the manifest topics of the addons in list that are on
// and may post to them (permission notify).
func notifyTopicsOf(list []addons.Installed) []notify.AddonTopic {
	var out []notify.AddonTopic
	for _, in := range list {
		if !in.Enabled || !slices.Contains(in.Manifest.Permissions, "notify") {
			continue
		}
		for _, n := range in.Manifest.Notify {
			out = append(out, notify.AddonTopic{Addon: in.ID, Topic: n.Topic, Audience: n.Audience, Personal: n.Personal,
				Title: map[string]string{"ru": n.Title.RU, "en": n.Title.EN}})
		}
	}
	return out
}

// newAddonHolds is the index of the files addons hold, over the file
// browser's roots; it knows the installed addons by their names.
func newAddonHolds(database *sql.DB, roots []files.Root) *addons.Holds {
	dirs := make([]string, len(roots))
	for i, r := range roots {
		dirs[i] = r.Dir
	}
	store := &addons.Store{DB: database}
	return &addons.Holds{
		Refs:  &addons.RefStore{DB: database},
		Roots: dirs,
		Installed: func(ctx context.Context) (map[string]string, error) {
			list, err := store.List(ctx)
			if err != nil {
				return nil, err
			}
			en := i18n.FromContext(ctx) == i18n.EN
			out := make(map[string]string, len(list))
			for _, in := range list {
				n := in.Manifest.Name
				out[in.ID] = n.RU
				if en && n.EN != "" || n.RU == "" {
					out[in.ID] = n.EN
				}
			}
			return out, nil
		},
	}
}

// addonMetadata: the metadata pass-through's sources, the ones that are on
// (no typed nil reaches an interface).
func addonMetadata(m metaSources) api.AddonMetadata {
	var out api.AddonMetadata
	if m.TMDB != nil {
		out.TMDB = m.TMDB
	}
	if m.MusicBrainz != nil {
		out.MusicBrainz = m.MusicBrainz
	}
	if m.OpenLibrary != nil {
		out.OpenLibrary = m.OpenLibrary
	}
	if m.Wikidata != nil {
		out.Wikidata = m.Wikidata
	}
	return out
}

// myShowsAccount adapts the MyShows client and puller to the accounts API.
type myShowsAccount struct {
	p *myshows.Puller
	c *myshows.Client
}

func (m myShowsAccount) Check(ctx context.Context, login string) error {
	_, err := m.c.ProfileShows(ctx, login)
	switch {
	case errors.Is(err, myshows.ErrNotFound):
		return accounts.ErrRemoteNotFound
	case errors.Is(err, myshows.ErrPrivate):
		return accounts.ErrRemoteForbidden
	}
	return err
}

func (m myShowsAccount) Pull(ctx context.Context, uid int64) error {
	_, err := m.p.PullOne(ctx, uid)
	return err
}

// fitRuns: the voice-over fit worker runs (in every build) when the
// server has a database and ffmpeg can be found.
func fitRuns(db *sql.DB, ffmpeg string) bool {
	if db == nil || ffmpeg == "" {
		return false
	}
	_, err := exec.LookPath(ffmpeg)
	return err == nil
}

// decoderMemory: the resident memory a decoding ffmpeg of voice-over
// cleaning may reach, pct of what this server may use (at least 512 MB;
// unknown off Linux: 2 GB).
func decoderMemory(pct int) int64 {
	const floor = 512 << 20
	limit, err := media.MemoryLimit()
	if err != nil {
		return 2 << 30
	}
	return max(floor, limit/100*int64(pct))
}

// newAudioModels is the server's local audio models, started in the
// background: checking the helper and, when they are on, the download.
func newAudioModels(ctx context.Context, database *sql.DB, dataDir string, changed func()) *localmodels.Service {
	const key = "audio_models"
	svc := &localmodels.Service{
		Store:   &audioml.Store{Dir: filepath.Join(dataDir, "models", "audio")},
		Changed: changed,
		Log:     slog.Warn,
		Load: func(ctx context.Context) bool {
			v, _, err := db.GetSetting(ctx, database, key)
			if err != nil {
				log.Printf("audio models: %v", err)
			}
			return v == "1"
		},
		Save: func(ctx context.Context, on bool) error {
			v := "0"
			if on {
				v = "1"
			}
			return db.PutSetting(ctx, database, key, v)
		},
	}
	if h, err := audioml.Find(""); err == nil {
		svc.Helper = h
	}
	go svc.Start(ctx)
	return svc
}
