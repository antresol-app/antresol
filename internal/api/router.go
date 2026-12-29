// Package api wires the HTTP router.
package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/antresol-app/antresol/internal/discovery"
	"github.com/antresol-app/antresol/internal/extsvc"
	"github.com/antresol-app/antresol/internal/publicurl"
	"io/fs"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/channels"
	"github.com/antresol-app/antresol/internal/disk"
	"github.com/antresol-app/antresol/internal/events"
	"github.com/antresol-app/antresol/internal/files"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/iptv"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/lyrics"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/mediaimport"
	"github.com/antresol-app/antresol/internal/metadata"
	"github.com/antresol-app/antresol/internal/metadata/animeseason"
	"github.com/antresol-app/antresol/internal/metadata/tmdb"
	"github.com/antresol-app/antresol/internal/music"
	"github.com/antresol-app/antresol/internal/notify"
	"github.com/antresol-app/antresol/internal/optimize"
	"github.com/antresol-app/antresol/internal/playlistimport"
	"github.com/antresol-app/antresol/internal/progress"
	"github.com/antresol-app/antresol/internal/screentime"
	"github.com/antresol-app/antresol/internal/segments"
	"github.com/antresol-app/antresol/internal/subtitles"
	"github.com/antresol-app/antresol/internal/together"
	"github.com/antresol-app/antresol/internal/tracking"
	"github.com/antresol-app/antresol/internal/trailers"
	"github.com/antresol-app/antresol/internal/version"
	"github.com/antresol-app/antresol/internal/vofit"
	"github.com/antresol-app/antresol/internal/webui"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Deps holds handler dependencies; extended by later tasks.
type Deps struct {
	Users    *auth.Store
	Sessions *auth.Sessions
	// Network says which clients are at home (passwordless profiles, first
	// setup); nil: loopback and private addresses, no trusted proxy.
	Network *auth.Network
	// Throttle counts failed password checks per client and profile; one
	// is shared by the web login, Subsonic and OPDS (nil: the web login
	// gets its own).
	Throttle *auth.Throttle

	// Library, playback and progress (all optional; mounted when Library and Progress are set).
	Library  *library.Repo
	Progress *progress.Store
	Jobs     *library.Jobs // scan/enrich job; nil disables POST /api/library/scan
	HLS      HLS           // usually *media.HLSManager
	DataDir  string        // images/ (TMDB cache) and subs/ (WebVTT cache) live here
	FFmpeg   string
	FFprobe  string
	// LocalName is the state of the server's name on the home network
	// (antresol.local, discovery), shown in «О сервере»; nil: "off".
	LocalName *discovery.Status
	// PublicURL is the server's public address (VAULT_PUBLIC_URL; "" when
	// unset), told to addons by /api/addon-core/v1/info.
	PublicURL string
	// PublicAddress is the address in force, VAULT_PUBLIC_URL or the one
	// saved in «Адрес сервера» (nil: PublicURL as it is).
	PublicAddress *publicurl.Address
	// MediaRoot is the server's media folder (VAULT_MEDIA_ROOT), told to
	// addons by /api/addon-core/v1/info ("" when unset).
	MediaRoot string
	// Probe overrides media.Probe (tests).
	Probe func(ctx context.Context, path string) (media.ProbeResult, error)
	// inputSubWait overrides inputSubWait, how long an input subtitle
	// conversion waits for a slot (tests).
	inputSubWait time.Duration
	// FrameRunner runs the ffmpeg of /api/images/frame (nil: cmd.Run; tests).
	FrameRunner media.Runner
	// Keyframe overrides media.KeyframeBefore (tests).
	Keyframe func(ctx context.Context, input string, t float64) (float64, error)
	// ClientIsRemote overrides Network for the playback quality cap
	// («Качество вне дома» applies outside the home network; tests).
	ClientIsRemote func(*http.Request) bool
	// AudioTranscoder runs the music/audiobook transcodes of
	// /api/tracks/{id}/stream and /api/audio/{fileId} (shared with
	// Subsonic); nil: one is made from FFmpeg with 4 slots.
	AudioTranscoder *media.AudioTranscoder
	// Music holds playlists, stars and plays; nil disables /api/music/*
	// (and the listening shelves of /api/home).
	Music *music.Store
	// ComicsCache is where RAR/7z volumes are unpacked for the page API
	// ("": DataDir/comics-cache).
	ComicsCache string

	// Tracking is ongoing tracking: marks, the feed and calendar of the
	// marked titles (/api/marks*, /api/tracking/*) and the «Вышло новое»
	// shelf of /api/home; nil disables them.
	Tracking *tracking.Service

	// Files is the file browser; nil disables /api/files/*.
	Files *files.Service

	// Events is the event bus behind GET /api/events; nil disables it.
	Events *events.Bus

	// DiskUsage is the media disk's fill level (GET /api/disk, and the disk
	// figures of /api/stats without the file browser); nil disables
	// /api/disk.
	DiskUsage func() (disk.Usage, error)

	// Accel holds the transcodes' hardware settings (the «transcoding»
	// block of /api/stats, «Настройки сервера → Перекодирование» at
	// /api/settings/transcoding*); nil: neither. TranscodingDefaults are
	// its settings before any were saved (VAULT_HWACCEL*).
	Accel               *media.Accel
	TranscodingDefaults media.AccelConfig

	// Storage enables the folder checks of «Настройки сервера → Медиатека»
	// and the first-run wizard (/api/settings/storage*, /api/setup/wizard*);
	// needs DB and MediaRoot. nil: none.
	Storage *StorageInfo

	// DB enables /api/stats* and /api/settings (admin).
	DB *sql.DB
	// SettingsDefaults are the settings before anything was saved;
	// ApplySettings puts saved settings into effect.
	SettingsDefaults AppSettings
	ApplySettings    func(AppSettings)

	// Subtitles searches and downloads OpenSubtitles subtitles (admin,
	// /api/subtitles/*); nil without a key (503).
	Subtitles *subtitles.Client

	// Genres names TMDB genre ids in the request's language (nil: the
	// stored names, mapped by i18n.Genre).
	Genres GenreNamer
	// Translations shows movies and series (titles, overviews, cast,
	// episodes) in the request's language when the library stores them in
	// another (nil: the stored text).
	Translations Translator
	// AnimeSeasons gives an anime series' own seasons (what its releases
	// call «Season 3» while TMDB lists one long season), for the «Как в
	// релизах» view of the episode list (/api/tracking/series/{tmdbId}/
	// episodes, animeSeasons); nil without a TMDB key: no such view.
	AnimeSeasons animeseason.Source
	// Related are the «Похожие» and «Коллекция» rows of movie and series
	// pages (/api/items/{id}/related, /api/items/{id}/collection); nil
	// without a TMDB key: no rows.
	Related RelatedSource
	// Voclean is «Очищенные озвучки» of the admin's server settings
	// (/api/admin/voclean*); nil: none.
	Voclean VocleanAdmin
	// Dialogues makes the dialogue tracks of stereo audio («Усиление
	// диалогов», dialogue.go); nil: only 5.1 and 7.1 are enhanced.
	Dialogues DialogueTracks
	// AudioModels is «Локальные аудиомодели» of the same section (nil: no
	// such switch).
	AudioModels AudioModelsAdmin
	// Trailers are the trailers of movie and series pages
	// (/api/items/{id}/trailers); nil without a TMDB key: none.
	Trailers TrailerSource
	// TrailerAddons plays those trailers inside the apps (the play URL of
	// each, /api/trailers/*) through the addons that declare
	// trailers.fetch (*addons.Trailers); TrailerLocal is a build's own
	// player, used while no such addon runs. Both nil: the apps play
	// trailers their own way.
	TrailerAddons trailers.Provider
	TrailerLocal  trailers.Provider
	// Ratings are the IMDb and Rotten Tomatoes ratings of
	// /api/ratings/{imdbId} (nil: none, the answer is {}).
	Ratings Ratings

	// DeviceLanguages: the language each profile's devices last stated
	// (made by the router when nil); a profile that chose no interface
	// language speaks it in work done without its request.
	DeviceLanguages *i18n.Seen

	// ServerID tells apps which server they talk to (GET /api/health);
	// "": loaded from DB (LoadServerID), none without DB.
	ServerID string

	// MediaKeys issues the native app's media keys (POST /api/auth/media-key)
	// and lets the session guard accept them on media routes (?mk=); nil
	// disables both.
	MediaKeys *auth.MediaKeys

	// DeviceCopies makes the native app's offline copies of videos
	// (/api/device-copies*) and keeps the comic page zips
	// (/api/comics/{fileId}/pages.zip); nil: both answer 503.
	DeviceCopies *media.DeviceCopies

	// Lyrics looks song words up online (LRCLIB) when the file has none or
	// only plain ones; nil: only the words in the files (tracks then say
	// hasLyrics only when they have some).
	Lyrics *lyrics.Client

	// External are «Внешние сервисы» (/api/settings/external): whether
	// Wikidata, the IMDb ratings, song words and the intro databases are
	// asked now (nil: their defaults, and the settings are not mounted).
	// ExternalChanged is told of a service a save turned on or off.
	External        *extsvc.Switches
	ExternalChanged func(id extsvc.ID, on bool)

	// Transcripts is the worker that makes the audiobooks' transcripts,
	// told when the speech or text model of the settings changes; nil: none.
	Transcripts Transcripts

	// Segments are the recap, intro and credits of the library's videos
	// (segments: of POST /api/play); nil: none.
	Segments Segmenter

	// Trickplay are the scrub previews of the library's videos
	// (/api/files/{fileId}/trickplay); nil: none (404).
	Trickplay Trickplay

	// Optimize is the media optimizer (/api/settings/optimize and
	// /api/admin/optimize/*); nil: none.
	Optimize *optimize.Service

	// Live is what the handlers note of the work for people that no manager
	// lists (direct plays, players' positions, who asked for a device copy,
	// downloads under way), for «Задачи → Сейчас»; nil: the router makes one.
	Live *LiveWork

	// Background are the workers «Задачи» shows the progress of
	// (/api/admin/tasks), besides the scan (Jobs) and Voclean.
	Background []BackgroundTask
	// Heavy is the queue of the heavy background tasks: its window
	// (/api/settings/heavy), «Run Now» (/api/admin/tasks/{id}/run) and what
	// each task waits for on «Задачи»; nil: none of these.
	Heavy HeavyQueue
	// Playing is told of every play of a film or an episode: its previews
	// and voice-overs are wanted now; nil: nobody is told.
	Playing interface{ Touch(itemID int64) }
	// NetTargets are the services «Состояние» checks the server reaches
	// (/api/admin/health/network); NetClient asks them (nil: a plain
	// client with netTimeout).
	NetTargets []NetTarget
	NetClient  *http.Client
	// TMDBClient is the client of the server's TMDB key, which «Состояние»
	// asks whether the key is accepted (POST /api/admin/selfcheck/tmdb); nil
	// without a key.
	TMDBClient *tmdb.Client

	// CastPhotos keeps the cast's TMDB photos in the image cache and
	// fetches a missing one on its first view; nil: cast photos 404.
	CastPhotos *tmdb.Photos
	// Artwork keeps TMDB posters and logos the same way (Size
	// tmdb.ArtSize): a title's art in the viewer's language when the
	// library stores another (/api/images/art/{name}); nil: the stored art.
	Artwork *tmdb.Photos

	// Notify is «Уведомления на почту» (/api/me/notify*, the admin's
	// /api/users/{id}/notify* and the letters' /api/notify/link/*); nil
	// disables them.
	Notify *notify.Service

	// ScreenTime counts and limits kid profiles' playback («Экранное
	// время»): /api/me/screen-time, the admin's /api/users/{id}/screen-time
	// and the checks of every playback route; nil: nothing is limited.
	ScreenTime *screentime.Service

	// Together keeps the sessions of «Смотреть вместе» (/api/me/together*);
	// nil disables them and the voice proxy. Needs DB and Users.
	Together *together.Store
	// TogetherRTC is the address of the voice service the core reaches
	// (VAULT_TOGETHER_RTC_URL, "http://together-voice:7880" by default):
	// the answer of GET /api/me/together/config and what /api/together/rtc/*
	// forwards to. "": the feature is off, whatever Together is.
	TogetherRTC string

	// Requests is where kids' requests get their titles (TMDB, covers, the
	// library): «Попросить» and the admin's «Запросы» (/api/requests*); nil
	// disables them. Needs DB.
	Requests RequestCatalog
	// RequestsOpen says whether kids' requests are on («Запросы детей»;
	// me.canRequest for a kid); nil: the server has none (me.requests is
	// then false for an admin too). The server sets it to RequestsSwitch.Open:
	// on unless the admin turned it off, no addon needed.
	RequestsOpen func(context.Context) bool
	// TVRememberProfiles is «Вход на ТВ» (AppSettings.TVRememberProfiles):
	// whether a TV keeps every profile that signed in on it, read by TVs
	// before anyone is signed in (GET /api/auth/tv-signin); nil: false. The
	// server sets it to TVSignInSwitch.Remember.
	TVRememberProfiles func(context.Context) bool
	// Titles are TMDB's movies and series for the title page of one that
	// is not in the library (GET /api/title/{kind}/{tmdbId}); nil without
	// a TMDB key: the page answers 503.
	Titles TitleSource

	// MediaImport is «Управление → Переезд» (admin, /api/migrate*): the
	// import from Jellyfin, Kavita and Audiobookshelf; the sources build adds
	// its own sources to the same service. nil disables it. Needs Users.
	MediaImport *mediaimport.Service

	// PlaylistImport is «Импорт медиатеки» (admin, /api/import/*): playlists
	// and favourites from files, matched and rebuilt in the library, in both
	// editions; the addons' import.* hooks add the music services to the
	// same service (its Connectors, Reads, Resolver and Catalog), and their
	// sign-ins come back through AddonHooks (ServiceOwner). nil disables
	// it. Needs Users.
	PlaylistImport *playlistimport.Service

	// LibraryOnly is me.libraryOnly: the server serves its library only
	// (always in the core build; VAULT_LIBRARY_ONLY in the sources build,
	// whose features that bring titles from outside are then nil).
	LibraryOnly bool

	// Channels are «ТВ-каналы» (/api/channels…); nil disables them. Needs
	// DB and Library.
	Channels *channels.Service
	// IPTV opens the channels to IPTV players (VAULT_IPTV=on): an M3U
	// playlist and an XMLTV guide on per-profile token URLs
	// (/iptv/{token}/…; an admin makes the links, /api/tv/links). Off by default: channels are
	// watched in Antresol's own apps.
	IPTV bool
	// ExtIPTV: external IPTV playlists and guides in «ТВ» (admin editor
	// /api/tv/…, external channels in the lists, guides and IPTV links);
	// nil: none. Needs Channels.
	ExtIPTV *iptv.Service

	// Accounts are the external-accounts routes (/api/accounts…); zero:
	// none.
	Accounts AccountRoutes

	// CoreRelease answers the latest public release of the server (its tag
	// and page) for «Обновления» (/api/updates); nil: the page says the
	// check is not available.
	CoreRelease func(ctx context.Context) (tag, page string, err error)

	// AppRelease answers the latest public release of the Android apps
	// (its tag, page and text, which carries the version code) for
	// /api/about; nil: the apps are told none.
	AppRelease func(ctx context.Context) (tag, page, body string, err error)

	// Addons are the installed addons (usually *addons.Manager): the admin
	// routes /api/addons*, the proxy /api/addons/{id}/x/…, the web bundles
	// /addons/{id}/ui/… and the addons' own /api/addon-core/v1/…; nil
	// disables them all. Needs Sessions.
	Addons addonRuntime
	// AddonRefs are the addons' file references and holds (migration
	// 0090) behind the core API's write routes; nil: those answer 503.
	AddonRefs *addons.RefStore
	// AddonHolds is the index of the files addons hold, behind the core
	// API's PUT /files/holds (it also wraps the file browser's hooks, see
	// addons.Holds.Wrap); nil: that route answers 503.
	AddonHolds *addons.Holds
	// AddonInputs are the external videos addons register for playback
	// (/api/addon-core/v1/play/inputs); nil: those routes answer 503.
	AddonInputs *addons.Inputs
	// AddonHooks calls the hooks addons declare (play.progress of inputs, library.pending);
	// the tracking routes take the addons' scan kinds from it (ScanKinds).
	// nil: none is called, and no addon kind is shown.
	AddonHooks *addons.Hooks
	// AddonRelay is the loopback relay the server's own ffmpeg reads addon
	// streams through (/api/addon-relay/…: a «ТВ» channel's titles from
	// an addon); nil: not mounted.
	AddonRelay *addons.Relay
	// InputBase is how ffmpeg reaches this server ("http://127.0.0.1:8420")
	// and InputToken the per-process token that lets it read an input
	// through the loopback relay /api/addon-input/… without a session;
	// either empty: inputs cannot play.
	InputBase, InputToken string
	// Images is the image cache (DataDir/images) the core API's /images
	// fills for addons; nil: off.
	Images *metadata.Images
	// Metadata are the providers the core API's metadata pass-through
	// (/api/addon-core/v1/metadata/{source}/…) calls with the server's
	// keys; a nil field is off.
	Metadata AddonMetadata
	// VoiceOverFit is the worker that fits the voice-over tracks placed
	// beside library files (the core API's /voiceover/fit queues them and
	// kicks it); nil (no ffmpeg): those routes answer 503.
	VoiceOverFit *vofit.Worker

	// fullDeps are the sources build's own dependencies (deps_full.go); an
	// empty struct in the core build, and in the sources build until it
	// has one again. Set them by name.
	fullDeps
}

// Transcripts is the part of *transcript.Worker the API uses.
type Transcripts interface {
	// Reconfigured: the models it asks changed; what failed is tried again.
	Reconfigured(ctx context.Context) error
}

// Segmenter is the part of *segments.Worker the API uses.
type Segmenter interface {
	// ForPlay is what is stored for a file, never waiting for a lookup.
	ForPlay(ctx context.Context, fileID, durationMs int64, movie bool) []segments.Play
	// CanFingerprint: ffmpeg can analyse episodes (chromaprint), shown on
	// «Перекодирование».
	CanFingerprint() bool
}

// LoadServerID returns the server's id (16 random bytes, hex), made once
// and kept in settings as server_id.
func LoadServerID(ctx context.Context, db *sql.DB) (string, error) {
	return auth.LoadOrCreateSetting(ctx, db, "server_id", 16)
}

func NewRouter(deps Deps) http.Handler { return newRouter(deps, nil) }

// newRouter builds the router; onLib (optional) gets the library handlers
// when they are mounted (NewRouterWithPlayer).
func newRouter(deps Deps, onLib func(*lib)) http.Handler {
	if deps.Live == nil {
		deps.Live = &LiveWork{}
	}
	if deps.DeviceLanguages == nil {
		deps.DeviceLanguages = &i18n.Seen{}
	}
	r := chi.NewRouter()
	r.Use(securityHeaders)
	// the request's interface language (ru | en) for everything below
	r.Use(i18n.Middleware)
	r.Use(csrf)
	r.Use(clientCaps)
	// an app below its platform's client protocol level: 426 client_too_old
	r.Use(clientTooOld)
	// JSON and the app's own text files, gzipped for a client that takes
	// it (a 160 KB downloads list is ~15 KB); media, images and the event
	// stream are left alone
	r.Use(compressText)
	if deps.ServerID == "" && deps.DB != nil {
		id, err := LoadServerID(context.Background(), deps.DB)
		if err != nil {
			log.Printf("api: server id: %v", err)
		}
		deps.ServerID = id
	}
	serverID := deps.ServerID
	r.Get("/api/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// bootId changes with every start: a page that restarted the server
		// waits for another one, not for the old process still shutting down
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "version": version.Version, "serverId": serverID, "bootId": bootID})
	})
	// the source offer and the licences (AGPL §13): public
	mountAbout(r, deps.AppRelease)
	// kids' requests: with the database and a catalog
	var requests *kidRequests
	requestsOpen := deps.RequestsOpen
	if deps.DB != nil && deps.Requests != nil {
		requests = &kidRequests{db: deps.DB, cat: deps.Requests, bus: deps.Events, notify: deps.Notify, open: deps.RequestsOpen,
			addons: NewAddonRequests(deps.AddonHooks)}
	} else {
		requestsOpen = nil
	}
	// the one session check of every authenticated route
	guard := &auth.Guard{Sessions: deps.Sessions, Network: deps.Network, Keys: deps.MediaKeys, Languages: deps.DeviceLanguages}
	mcp := mountAccountRoutes(r, deps, guard, requestsOpen)
	h := mountLibraryRoutes(r, deps, guard, requests, onLib)
	if deps.Notify != nil {
		mountNotifyLinks(r, deps.Notify) // the letters' links: a token, no session
	}
	mountServerRoutes(r, deps, guard)
	// the sources build's own routes (none in the core build)
	mountFull(r, deps, guard, h)
	if deps.Sessions != nil && deps.Files != nil {
		authed(r, guard, func(r chi.Router) {
			mountFiles(r, deps.Files)
			mountItemDelete(r, deps.Files, deps.Events)
		})
	}
	mountAddonRoutes(r, deps, guard, h, requests)
	mountTogetherRTC(r, deps) // the voice service's signalling: its own token, no session
	if deps.AddonRelay != nil {
		// the key and the token in the path, loopback only, no session
		r.Get(addons.RelayPrefix+"*", deps.AddonRelay.ServeHTTP)
		r.Head(addons.RelayPrefix+"*", deps.AddonRelay.ServeHTTP)
	}
	r.Handle("/api/*", http.NotFoundHandler())
	r.NotFound(spa(webui.FS).ServeHTTP)
	if mcp != nil {
		mcp.api = r // the tools call the routes above
	}
	return r
}

// authed mounts mount behind the session check.
func authed(r chi.Router, guard *auth.Guard, mount func(chi.Router)) {
	r.Group(func(r chi.Router) {
		r.Use(guard.Require)
		mount(r)
	})
}

// mountAccountRoutes mounts what concerns the signed-in profile itself: API
// keys and MCP, sign-in, managed accounts, TV pairing and the local name.
// The MCP server (nil without the database) is given the router's routes
// by the caller.
func mountAccountRoutes(r chi.Router, deps Deps, guard *auth.Guard, requestsOpen func(context.Context) bool) *mcpServer {
	// personal API keys («Ключи API и ИИ») and the MCP server that takes them
	var mcp *mcpServer
	if deps.DB != nil && deps.Sessions != nil {
		guard.APIKeys = auth.NewAPIKeys(deps.DB)
		mcp = &mcpServer{addons: deps.Addons}
		authed(r, guard, func(r chi.Router) {
			mountAPIKeys(r, guard.APIKeys, deps.PublicURL)
			mountMCP(r, mcp)
		})
	}
	if deps.Users != nil && deps.Sessions != nil {
		mountTVSignIn(r, deps.TVRememberProfiles)
		mountAuth(r, deps.Users, guard, deps.Throttle, deps.LibraryOnly || libraryEdition, deps.Addons != nil, requestsOpen,
			func(ctx context.Context) {
				if deps.Storage != nil {
					markWizardPending(ctx, deps.DB) // the steps after the administrator
				}
			},
			func(ctx context.Context, id int64) {
				if deps.Notify != nil {
					if err := deps.Notify.ForgetTelegram(ctx, id); err != nil {
						log.Printf("notify: telegram of profile %d that became a kid: %v", id, err)
					}
				}
			})
		// «Отдельная история на этом устройстве» (managed accounts)
		authed(r, guard, func(r chi.Router) { mountManaged(r, deps.Users, deps.Sessions, deps.Progress) })
	}
	// sign-in on a TV by QR code (/api/auth/pair/*)
	if deps.Users != nil && deps.Sessions != nil && deps.DB != nil {
		mountPairing(r, deps, guard, requestsOpen)
	}
	// the address to open on the home network («О сервере»): for the signed in
	if deps.Sessions != nil {
		authed(r, guard, func(r chi.Router) { mountLocalName(r, deps.LocalName) })
	}
	return mcp
}

// mountLibraryRoutes mounts the library handlers and everything that reads
// them: playback, books, music, kids' requests, «ТВ» channels. It returns
// the handlers (nil when the library is not mounted).
func mountLibraryRoutes(r chi.Router, deps Deps, guard *auth.Guard, requests *kidRequests, onLib func(*lib)) *lib {
	if deps.Sessions == nil || deps.Library == nil || deps.Progress == nil {
		return nil
	}
	if deps.AudioTranscoder == nil {
		ff := deps.FFmpeg
		if ff == "" {
			ff = "ffmpeg"
		}
		deps.AudioTranscoder = &media.AudioTranscoder{FFmpeg: ff, Limit: defaultAudioLimit}
	}
	if deps.ComicsCache == "" && deps.DataDir != "" {
		deps.ComicsCache = filepath.Join(deps.DataDir, "comics-cache")
	}
	sweepSubs(deps.DataDir)
	h := &lib{Deps: deps, guard: guard, comics: newComicArchives(comicArchivesOpen, deps.ComicsCache), requests: requests, titleRatings: &ratingCache{}}
	if requests != nil {
		h.titleRatings = &requests.ratings
	}
	if deps.TrailerAddons != nil || deps.TrailerLocal != nil {
		h.trailerKeys = trailers.NewListed(trailerKeysFile(deps.DataDir))
	}
	if onLib != nil {
		onLib(h)
	}
	var ca *channelsAPI
	authed(r, guard, func(r chi.Router) {
		mountLibrary(r, h)
		mountRelated(r, h)
		mountPlay(r, h)
		mountTrackPrefs(r, h)
		mountUILanguage(r, h)
		mountAudio(r, h)
		mountBooks(r, h)
		mountAnnotations(r, h)
		mountComics(r, h)
		mountDeviceCopies(r, h)
		if deps.Music != nil {
			mountMusic(r, h)
		}
		mountImages(r, h)
		mountSubtitles(r, h)
		if deps.Notify != nil && deps.Users != nil {
			mountNotify(r, h)
		}
		mountTrickplay(r, h)
		if deps.Tracking != nil {
			mountTracking(r, h)
		}
		mountScreenTime(r, h)
		if requests != nil {
			mountKidRequests(r, requests)
		} else if deps.DB != nil {
			// no catalog: nothing to ask for, but the admin's page still has its lists (empty)
			mountRequestLists(r, &kidRequests{db: deps.DB})
		}
		mountTitle(r, h)
		if deps.DB != nil && deps.Users != nil {
			mountSendto(r, h) // «Продолжить на TV»: sessions only (API keys: keyForbidden)
			mountTogether(r, h)
		}
		if w, ok := deps.Translations.(translationWarmer); ok && deps.DB != nil {
			// cards' text and logos in the profiles' languages, fetched ahead
			w.SetWarm(h.warmTitles, translationWarmEvery)
		}
		if deps.Channels != nil && deps.DB != nil {
			ca = newChannelsAPI(deps, h)
			if deps.Translations != nil {
				// the guide's text in the viewers' languages, fetched ahead
				deps.Channels.SetWarm((&guideWarmer{h: h, svc: deps.Channels}).warm)
			}
			mountChannels(r, ca)
			if deps.IPTV {
				mountIPTVLinks(r, ca)
			}
			if deps.ExtIPTV != nil {
				mountIPTVAdmin(r, &iptvAdmin{ca: ca, svc: deps.ExtIPTV, sessions: deps.Sessions, links: deps.IPTV})
			}
		}
	})
	if ca != nil && deps.IPTV {
		mountIPTV(r, ca) // a token in the path, no session (h: the guide's language)
	}
	return h
}

// mountServerRoutes mounts the server's own pages: events, disk, stats,
// settings, storage, imports and the accounts of a build that has them.
func mountServerRoutes(r chi.Router, deps Deps, guard *auth.Guard) {
	if deps.Sessions != nil && deps.Events != nil {
		authed(r, guard, func(r chi.Router) {
			var forAdults addonForAdults
			if rt := deps.Addons; rt != nil {
				forAdults = func(ctx context.Context, id string) bool {
					in, err := rt.Get(ctx, id)
					return err == nil && in.Manifest.ForAdults()
				}
			}
			mountEvents(r, deps.Events, forAdults, guard.Recheck)
		})
	}
	if deps.Sessions != nil {
		authed(r, guard, func(r chi.Router) {
			mountPendingCards(r, deps.AddonHooks, func(r *http.Request) int { return remoteMaxHeight(&deps, r) })
		})
	}
	if deps.Sessions != nil && deps.DiskUsage != nil {
		authed(r, guard, func(r chi.Router) { mountDisk(r, deps.DiskUsage) })
	}
	if deps.Sessions != nil && deps.DB != nil {
		authed(r, guard, func(r chi.Router) {
			mountStats(r, newStats(deps, time.Now))
			mountSettings(r, newSettingsAPI(deps))
			mountExternal(r, deps)
			mountUpdates(r, deps.CoreRelease)
			mountTranscoding(r, deps)
			mountOptimize(r, deps)
			mountStorage(r, deps)
			mountVoclean(r, deps)
			mountDialogue(r, deps.DB)
			mountTasks(r, deps)
			mountHeavy(r, deps)
			mountSelfCheck(r, deps)
		})
	}
	if deps.Sessions != nil && deps.Users != nil && deps.MediaImport != nil {
		authed(r, guard, func(r chi.Router) { mountMediaImport(r, deps) })
	}
	if deps.Sessions != nil && deps.PlaylistImport != nil {
		authed(r, guard, func(r chi.Router) { mountImport(r, deps) })
	}
	if deps.Sessions != nil {
		mountAccounts(r, guard, deps.Accounts)
	}
}

// mountAddonRoutes mounts the addons' management, their calls into the core
// and their inputs' playback.
func mountAddonRoutes(r chi.Router, deps Deps, guard *auth.Guard, h *lib, requests *kidRequests) {
	if deps.Sessions != nil && deps.Addons != nil {
		aa := newAddonsAPI(deps)
		aa.requests = requests // /requests/approve (nil: 503)
		authed(r, guard, func(r chi.Router) { mountAddons(r, aa) })
		mountAddonCore(r, aa) // an addon's token, no session
	}
	if deps.Sessions != nil && deps.AddonInputs != nil && h != nil {
		ip := newInputPlay(h, deps)
		mountInputRelay(r, ip) // the per-process token on loopback, no session
		authed(r, guard, func(r chi.Router) { mountInputPlay(r, ip) })
	}
}

// compressTypes are the response types the router gzips: the API's JSON
// and the web app's text files. Never media, images, archives or
// text/event-stream (its events must reach the tab at once).
var compressTypes = []string{"application/json", "text/html", "text/css", "text/javascript", "application/javascript",
	"application/manifest+json", "image/svg+xml", "text/plain", "application/xml", "audio/x-mpegurl",
	"text/xml", "application/atom+xml"} // Subsonic's XML, OPDS feeds

// compressText gzips the GET responses of compressTypes. Media routes and
// range requests are passed straight through, unwrapped: a wrapped writer
// would cost them net/http's sendfile.
func compressText(next http.Handler) http.Handler {
	z := middleware.Compress(5, compressTypes...)(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Range") != "" || r.Header.Get("Upgrade") != "" ||
			mediaRoute(r.URL.Path) || addonProxyRoute(r.URL.Path) || togetherRTCRoute(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		z.ServeHTTP(&varyWriter{ResponseWriter: w}, r)
	})
}

// varyWriter adds Vary: Accept-Encoding to every compressible answer, the
// plain ones too (the compressor adds it only to what it compresses): a
// shared cache must not hand one client's encoding to another.
type varyWriter struct {
	http.ResponseWriter
	done bool
}

func (v *varyWriter) vary() {
	if v.done {
		return
	}
	v.done = true
	h := v.Header()
	if !compressible(h.Get("Content-Type")) {
		return
	}
	for _, x := range h.Values("Vary") {
		for _, f := range strings.Split(x, ",") {
			if strings.EqualFold(strings.TrimSpace(f), "Accept-Encoding") {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

func (v *varyWriter) WriteHeader(code int) { v.vary(); v.ResponseWriter.WriteHeader(code) }

func (v *varyWriter) Write(b []byte) (int, error) {
	if !v.done && v.Header().Get("Content-Type") == "" {
		v.Header().Set("Content-Type", http.DetectContentType(b)) // as net/http would
	}
	v.vary()
	return v.ResponseWriter.Write(b)
}

func (v *varyWriter) Flush() {
	if f, ok := v.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (v *varyWriter) Unwrap() http.ResponseWriter { return v.ResponseWriter }

// mediaRoute: the API's binary and streamed responses (files, streams,
// images, archives, the event stream).
func mediaRoute(p string) bool {
	for _, pre := range []string{"/api/stream/", "/api/hls/", "/api/audio/", "/api/download/",
		"/api/images/", "/api/comics/", "/api/device-copies/", "/api/events", "/api/files/content",
		"/api/files/thumb", "/api/subs/", "/api/channels/live/", "/api/addon-input/", addons.RelayPrefix} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	if id, ok := strings.CutPrefix(p, "/api/play/input/"); ok {
		// an addon input's file as it is (its info, play, progress and subtitles are not)
		id, ok = strings.CutSuffix(id, "/direct")
		return ok && id != "" && !strings.Contains(id, "/")
	}
	if strings.HasPrefix(p, "/iptv/") {
		// the IPTV players' streams and pictures (their playlist and guide are text)
		return strings.Contains(p, "/live/") || strings.Contains(p, "/logo/") || strings.Contains(p, "/art/")
	}
	return strings.HasPrefix(p, "/api/") && (strings.HasSuffix(p, "/stream") || strings.HasSuffix(p, "/zip") ||
		strings.Contains(p, "/trickplay"))
}

// compressible reports whether the router gzips a response of type ct.
func compressible(ct string) bool {
	ct, _, _ = strings.Cut(ct, ";")
	return slices.Contains(compressTypes, strings.TrimSpace(ct))
}

// securityHeaders: every answer says it is not to be sniffed, keeps the path
// and query out of what other sites are sent as Referer (the browser's own
// default, spelled out) and gives the page no camera or location, and the
// microphone to its own origin alone («Смотреть вместе» talks through it;
// nothing is heard until a person allows it in the browser). A handler that
// sets its own (no-referrer, say) overrides them.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(self), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

// appCSP is the Content-Security-Policy of the web app. Only the app's own
// scripts run: book sections are same-origin blob: iframes that inherit this
// policy, so scripts inside an EPUB (inline, external or on* handlers) are
// blocked. blob: covers hls.js (MediaSource, its worker), pdf.js's worker
// and foliate's section documents, styles and fonts; images may come from
// metadata hosts (TMDB, Cover Art Archive posters in search results).
// External IPTV channels play the provider's stream directly (hls.js fetches
// its playlists and segments, Safari loads it as media), so media and
// connections may go to any http(s) host; scripts stay same-origin only.
// ws: and wss: are the voice service's signalling of «Смотреть вместе»
// (a WebSocket to this same origin, /api/together/rtc): 'self' does not
// cover a WebSocket in every browser.
// A trailer the server does not play opens in the official embedded player
// (frame-src trailerFrameSrc).
const appCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline' blob:; " +
	"img-src * data: blob:; font-src 'self' data: blob:; media-src 'self' blob: http: https:; connect-src 'self' blob: http: https: ws: wss:; " +
	"worker-src 'self' blob:; frame-src 'self' blob: " + trailerFrameSrc + "; manifest-src 'self'; object-src 'none'; " +
	"base-uri 'self'; form-action 'self'; frame-ancestors 'self'"

// spa serves static files from fsys, falling back to index.html for unknown
// paths (client routes); missing files under assets/ are 404. The service
// worker (/sw.js) is no-cache.
func spa(fsys fs.FS) http.Handler {
	files := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Security-Policy", appCSP)
		p := strings.TrimPrefix(req.URL.Path, "/")
		if p != "" {
			if st, err := fs.Stat(fsys, p); err == nil && !st.IsDir() {
				if p == "sw.js" {
					// the browser checks for a new service worker on every load
					w.Header().Set("Cache-Control", "no-cache")
				}
				if strings.HasPrefix(p, "assets/") {
					// a build's hashed file never changes under its name
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, req)
				return
			}
		}
		// A missing build asset (a tab open across an upgrade asks for the old
		// hashed chunk) is a 404, not index.html served as JavaScript.
		if strings.HasPrefix(p, "assets/") {
			http.NotFound(w, req)
			return
		}
		b, err := fs.ReadFile(fsys, "index.html")
		if err != nil {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(b)
	})
}
