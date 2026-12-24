// Package config loads Vault configuration from VAULT_* environment variables.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/extsvc"
	"github.com/antresol-app/antresol/internal/mediaimport"
)

type Config struct {
	Listen    string
	DataDir   string
	MediaRoot string

	// The Jellyfin-compatible API (Swiftfin, Infuse) also gets a listener
	// of its own (VAULT_JELLYFIN_LISTEN, ":8096", the port those apps
	// expect; "off" disables it), and reports JellyfinVersion
	// (VAULT_JELLYFIN_VERSION) as the server version.
	JellyfinListen  string
	JellyfinVersion string

	// ExtraRoots (VAULT_EXTRA_ROOTS, "id=/abs/dir;id2=/abs/dir2") adds
	// admin-only roots to the file browser; parsed by files.ExtraRoots.
	ExtraRoots string

	// Addons (VAULT_ADDONS, on unless "off") are separate programs the
	// server installs and supervises. AddonsDir is $VAULT_DATA_DIR/addons;
	// AddonsDev (VAULT_ADDONS_DEV, relative to the data dir) holds local
	// addons for development ("": none).
	Addons    bool
	AddonsDir string
	AddonsDev string
	// AddonsPin (VAULT_ADDONS_PIN, "id@version[,…]", "": none) are the
	// releases from AddonsDev the server installs at boot and locks
	// (addons.ParsePins reads it; cmd/vault refuses a bad one).
	AddonsPin string
	// AddonsAcceptUnsigned (VAULT_ADDONS_ACCEPT_UNSIGNED=on) lets an addon
	// take a profile header the server did not sign; the server signs it
	// either way, and an addon refuses an unsigned one unless this is set
	// (an escape hatch for requests made by hand).
	AddonsAcceptUnsigned bool

	// Relative to MediaRoot.
	MoviesDir     string
	SeriesDir     string
	MusicDir      string
	BooksDir      string
	EbooksDir     string // VAULT_EBOOKS_DIR
	AudiobooksDir string // VAULT_AUDIOBOOKS_DIR
	ComicsDir     string // VAULT_COMICS_DIR (manga and comics live together)
	// Library is every kind's folders, as the settings list them (empty
	// kinds: the *Dir above alone, see Folders). Each kind's first folder is
	// its *Dir: the default destination of downloads and uploads.
	Library Folders

	TMDBKey       string
	TMDBBaseURL   string
	TMDBImageBase string
	// Music and book metadata sources; "off" disables one (e2e sets all to
	// off). VAULT_OPENLIBRARY_BASEURL=off also disables its covers.
	MusicBrainzURL       string // VAULT_MUSICBRAINZ_BASEURL
	CoverArtURL          string // VAULT_COVERART_BASEURL
	OpenLibraryURL       string // VAULT_OPENLIBRARY_BASEURL
	OpenLibraryCoversURL string // VAULT_OPENLIBRARY_COVERS_BASEURL
	// OpenSubtitles (automatic subtitles): off without a key; "off" as the
	// base URL also disables it. User and password raise the daily quota.
	OpenSubtitlesKey      string // VAULT_OPENSUBTITLES_KEY
	OpenSubtitlesUser     string // VAULT_OPENSUBTITLES_USER
	OpenSubtitlesPassword string // VAULT_OPENSUBTITLES_PASSWORD
	OpenSubtitlesURL      string // VAULT_OPENSUBTITLES_BASEURL
	FFmpeg, FFprobe       string
	HWAccel               string // auto|qsv|vaapi|nvenc|videotoolbox|none
	// HWAccelDevice is the DRM render node of vaapi (VAULT_HWACCEL_DEVICE;
	// "": the first /dev/dri/renderD*).
	HWAccelDevice string
	// TranscodeDir holds HLS session segments (VAULT_TRANSCODE_DIR; a
	// relative path is under MediaRoot; default DataDir/hls). Point it at
	// the media disk: a session keeps minutes of video there.
	TranscodeDir string
	// TranscodeMaxBytes is the total size of all HLS sessions; above it the
	// sessions nobody watches are stopped (VAULT_TRANSCODE_MAX_BYTES).
	TranscodeMaxBytes int64
	// CleanedAudioDir holds the cleaned voice-overs (VAULT_CLEANED_AUDIO_DIR; a
	// relative path is under the media root), by default DataDir/audio.
	CleanedAudioDir string
	// DeviceCopyDir holds the native app's offline copies of videos and the
	// comic page zips (VAULT_DEVICE_COPY_DIR; a relative path is under
	// MediaRoot; default TranscodeDir/device); DeviceCopyMaxBytes is their
	// total size (VAULT_DEVICE_COPY_MAX_BYTES, 50 GiB): above it the least
	// recently downloaded ones are deleted. DeviceCopyMaxAge is how long a
	// copy may sit without being fetched (VAULT_DEVICE_COPY_MAX_AGE, a count
	// of days, default 7; 0 keeps them until the size limit): a longer idle
	// one is deleted, never one fetched within the last 48 hours.
	DeviceCopyDir      string
	DeviceCopyMaxBytes int64
	DeviceCopyMaxAge   time.Duration
	// ChannelsMax is how many «ТВ-каналы» may stream at once, one live
	// encoder each, in TranscodeDir/live (VAULT_CHANNELS_MAX, default 3;
	// 0 turns channel streaming off).
	ChannelsMax int
	// IPTV opens the channels to IPTV players: M3U and XMLTV on token URLs
	// (VAULT_IPTV=on; default off — channels are watched in the apps).
	IPTV bool

	// TrustedNets (VAULT_TRUSTED_NETS) are extra home networks on top of
	// loopback, RFC1918 and IPv6 ULA/link-local; TrustedProxies
	// (VAULT_TRUSTED_PROXIES) are reverse proxies whose X-Forwarded-For is
	// believed (the Nginx Proxy Manager host). Comma-separated CIDRs or IPs.
	TrustedNets    []netip.Prefix
	TrustedProxies []netip.Prefix
	// TrustedHosts (VAULT_TRUSTED_HOSTS): names, besides the public
	// address's, that a home visitor may reach the server by ("media.lan",
	// "*.example.org"); other names count as away from home (auth.HostPolicy).
	TrustedHosts []string

	// RepackTS (VAULT_REPACK_TS=on; default off): films and episodes in
	// MPEG-TS (.ts, .m2ts, .mts) are repacked into Matroska without
	// re-encoding after a scan, for fast seeks (library.Repacker). Off by
	// default: a first run would copy every such film at once. Either way
	// the originals kept from earlier repacks are removed after a week.
	RepackTS bool

	// The media servers' data for «Переезд», mounted read-only under
	// ImportDir (VAULT_IMPORT_DIR, /import): jellyfin/jellyfin.db,
	// kavita/kavita.db, audiobookshelf/absdatabase.sqlite (the sources build
	// adds its own old services there).
	ImportDir string
	// ImportPaths rewrites the paths Kavita and Audiobookshelf keep
	// (VAULT_IMPORT_PATHS, "from=to,from=to"; the longest prefix wins).
	// Default: /books/ebooks, /books/manga, /audiobooks, /ebooks → the
	// book folders.
	ImportPaths mediaimport.PathMap
	// importPathsSet: ImportPaths came from VAULT_IMPORT_PATHS, not from the
	// book folders (WithFolders leaves it alone then).
	importPathsSet bool

	// LibraryOnly: the server serves its library alone. Always true in the
	// core build (built without -tags sources); the sources build's own
	// configuration sets it from VAULT_LIBRARY_ONLY.
	LibraryOnly bool

	// Acquisition holds the settings of the sources build's features that
	// bring titles from outside; an empty struct in the core build.
	Acquisition

	// The external services («Внешние сервисы», internal/extsvc): the
	// address each is asked at ("" only when its variable is "off"), and
	// ExternalEnv, the services their variable turns on or off. Whether a
	// service without its variable is on is the admin's choice in the
	// settings, else extsvc.Default: the server checks extsvc.Switches
	// before every request, not these fields.
	//
	// LRCLibURL (VAULT_LRCLIB_URL, default https://lrclib.net): song words.
	LRCLibURL string
	// WikidataURL (VAULT_WIKIDATA_BASEURL, "on": DefaultWikidataURL):
	// franchises, Rotten Tomatoes scores, the other names of books.
	WikidataURL string
	// IMDbRatingsURL (VAULT_IMDB_RATINGS_URL, "on": DefaultIMDbRatingsURL):
	// the IMDb dataset title.ratings.tsv.gz (personal, non-commercial use).
	IMDbRatingsURL string
	// SegmentsOnline (VAULT_SEGMENTS_ONLINE "on"/"off"): false only when
	// "off": TheIntroDB and IntroDB are not asked where recaps, intros and
	// credits are.
	SegmentsOnline bool
	// ExternalEnv: the services a variable above sets ("off": false; "on" or
	// an address: true), which the settings cannot change.
	ExternalEnv map[extsvc.ID]bool
	// PublicURL is how browsers reach this server ("https://vault.example.org",
	// VAULT_PUBLIC_URL, no trailing slash): the links of notification
	// letters and (sources build) the library import's OAuth redirects.
	// "": letters carry no links.
	PublicURL string
	// TogetherRTCURL is where the core reaches the voice service of «Смотреть
	// вместе» (VAULT_TOGETHER_RTC_URL, no trailing slash). "": the feature
	// is off, which is what unset, blank and "off" mean: nothing of it runs
	// on a server that has not been given the address.
	TogetherRTCURL string
	// VocleanDecoderMemoryPct: the share of the memory this server may use
	// (its cgroup's limit, else the machine's) a decoding ffmpeg of
	// voice-over cleaning may grow to before it is killed
	// (VAULT_VOCLEAN_DECODER_MEMORY, percent 1–90, default 10; at least
	// 512 MB). A decoder needs some 70 MB.
	VocleanDecoderMemoryPct int

	// The apps find the server on the home network (internal/discovery):
	// MDNS (VAULT_MDNS, on unless "off") advertises _antresol._tcp, and
	// DiscoveryPort (VAULT_DISCOVERY_PORT, 8420; "off" or 0: none) is the
	// UDP port of the probe responder. VAULT_DISCOVERY=off turns both off.
	// ServerName (VAULT_SERVER_NAME, "Antresol") is the name they list.
	MDNS          bool
	DiscoveryPort int
	ServerName    string
	// AnnounceDir (VAULT_ANNOUNCE_DIR, "": none) is the folder shared with
	// the mDNS announcer service (`vault mdns-announce`, compose.yml): on a
	// bridge network the server tells it who it is there, and reads back
	// the home-network name it holds (internal/discovery/share.go).
	AnnounceDir string
}

// DefaultIMDbRatingsURL is IMDb's own copy of the ratings dataset.
const DefaultIMDbRatingsURL = "https://datasets.imdbws.com/title.ratings.tsv.gz"

// DefaultWikidataURL is the public Wikidata.
const DefaultWikidataURL = "https://www.wikidata.org"

// DefaultLRCLibURL is the public LRCLIB.
const DefaultLRCLibURL = "https://lrclib.net"

// ParsePrefixes reads a comma-separated list of CIDRs or bare IPs.
func ParsePrefixes(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if strings.Contains(f, "/") {
			p, err := netip.ParsePrefix(f)
			if err != nil {
				return nil, err
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, err
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// ParseHosts reads comma-separated host names, lower case ("media.lan",
// "*.example.org"); an entry with a scheme, a port or a path is an error.
func ParseHosts(s string) ([]string, error) {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.ToLower(strings.TrimSpace(f)); f == "" {
			continue
		}
		if strings.ContainsAny(f, "/:@ ") {
			return nil, fmt.Errorf("%q is not a host name (no scheme, port or path)", f)
		}
		out = append(out, strings.TrimSuffix(f, "."))
	}
	return out, nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// defaultMediaRoot picks the media root when VAULT_MEDIA_ROOT is unset:
// /media when it exists (the Docker mount), else ./media (made absolute).
func defaultMediaRoot(stat func(path string) (isDir, nonEmpty bool)) string {
	if dir, _ := stat("/media"); dir {
		return "/media"
	}
	if abs, err := filepath.Abs("media"); err == nil {
		return abs
	}
	return "media"
}

func statDir(path string) (isDir, nonEmpty bool) {
	f, err := os.Open(path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.IsDir() {
		return false, false
	}
	names, _ := f.Readdirnames(1)
	return true, len(names) > 0
}

// Load reads configuration from the environment, applying defaults.
func Load() (Config, error) {
	c := Config{
		Listen:                env("VAULT_LISTEN", ":8420"),
		JellyfinListen:        env("VAULT_JELLYFIN_LISTEN", ":8096"),
		JellyfinVersion:       env("VAULT_JELLYFIN_VERSION", "12.1.0"),
		DataDir:               env("VAULT_DATA_DIR", "./data"),
		MediaRoot:             os.Getenv("VAULT_MEDIA_ROOT"),
		ExtraRoots:            os.Getenv("VAULT_EXTRA_ROOTS"),
		MoviesDir:             env("VAULT_MOVIES_DIR", "media/movies"),
		SeriesDir:             env("VAULT_SERIES_DIR", "media/series"),
		MusicDir:              env("VAULT_MUSIC_DIR", "media/music"),
		BooksDir:              env("VAULT_BOOKS_DIR", "media/books"),
		TMDBKey:               os.Getenv("VAULT_TMDB_KEY"),
		TMDBBaseURL:           env("VAULT_TMDB_BASEURL", "https://api.themoviedb.org/3"),
		TMDBImageBase:         env("VAULT_TMDB_IMAGEBASE", "https://image.tmdb.org/t/p"),
		MusicBrainzURL:        env("VAULT_MUSICBRAINZ_BASEURL", "https://musicbrainz.org/ws/2"),
		CoverArtURL:           env("VAULT_COVERART_BASEURL", "https://coverartarchive.org"),
		OpenLibraryURL:        env("VAULT_OPENLIBRARY_BASEURL", "https://openlibrary.org"),
		OpenLibraryCoversURL:  env("VAULT_OPENLIBRARY_COVERS_BASEURL", "https://covers.openlibrary.org"),
		OpenSubtitlesKey:      os.Getenv("VAULT_OPENSUBTITLES_KEY"),
		OpenSubtitlesUser:     os.Getenv("VAULT_OPENSUBTITLES_USER"),
		OpenSubtitlesPassword: os.Getenv("VAULT_OPENSUBTITLES_PASSWORD"),
		OpenSubtitlesURL:      env("VAULT_OPENSUBTITLES_BASEURL", "https://api.opensubtitles.com/api/v1"),
		FFmpeg:                env("VAULT_FFMPEG", "ffmpeg"),
		FFprobe:               env("VAULT_FFPROBE", "ffprobe"),
		HWAccel:               env("VAULT_HWACCEL", "auto"),
		HWAccelDevice:         env("VAULT_HWACCEL_DEVICE", ""),
	}
	if c.MediaRoot == "" {
		c.MediaRoot = defaultMediaRoot(statDir)
	}
	// the book kinds live under VAULT_BOOKS_DIR unless set one by one
	c.EbooksDir = env("VAULT_EBOOKS_DIR", filepath.Join(c.BooksDir, "ebooks"))
	c.AudiobooksDir = env("VAULT_AUDIOBOOKS_DIR", filepath.Join(c.BooksDir, "audiobooks"))
	c.ComicsDir = env("VAULT_COMICS_DIR", filepath.Join(c.BooksDir, "manga"))
	c.Addons = os.Getenv("VAULT_ADDONS") != "off"
	c.RepackTS = os.Getenv("VAULT_REPACK_TS") == "on"
	c.AddonsDir = filepath.Join(c.DataDir, "addons")
	c.AddonsPin = strings.TrimSpace(os.Getenv("VAULT_ADDONS_PIN"))
	c.AddonsAcceptUnsigned = os.Getenv("VAULT_ADDONS_ACCEPT_UNSIGNED") == "on"
	if v := os.Getenv("VAULT_ADDONS_DEV"); v != "" {
		c.AddonsDev = v
		if !filepath.IsAbs(v) {
			c.AddonsDev = filepath.Join(c.DataDir, v)
		}
	}
	c.TranscodeDir = filepath.Join(c.DataDir, "hls")
	if v := os.Getenv("VAULT_TRANSCODE_DIR"); v != "" {
		c.TranscodeDir = c.Abs(v)
	}
	c.TranscodeMaxBytes = 20 << 30
	if v := os.Getenv("VAULT_TRANSCODE_MAX_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return c, fmt.Errorf("VAULT_TRANSCODE_MAX_BYTES: %w", err)
		}
		c.TranscodeMaxBytes = n
	}
	c.DeviceCopyDir = filepath.Join(c.TranscodeDir, "device")
	if v := os.Getenv("VAULT_DEVICE_COPY_DIR"); v != "" {
		c.DeviceCopyDir = c.Abs(v)
	}
	c.CleanedAudioDir = filepath.Join(c.DataDir, "audio")
	if v := os.Getenv("VAULT_CLEANED_AUDIO_DIR"); v != "" {
		c.CleanedAudioDir = c.Abs(v)
	}
	c.DeviceCopyMaxBytes = 50 << 30
	if v := os.Getenv("VAULT_DEVICE_COPY_MAX_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return c, fmt.Errorf("VAULT_DEVICE_COPY_MAX_BYTES: %w", err)
		}
		c.DeviceCopyMaxBytes = n
	}
	c.DeviceCopyMaxAge = 7 * 24 * time.Hour
	if v := os.Getenv("VAULT_DEVICE_COPY_MAX_AGE"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 36500 {
			return c, fmt.Errorf("VAULT_DEVICE_COPY_MAX_AGE: %q is not a count of days", v)
		}
		c.DeviceCopyMaxAge = time.Duration(n) * 24 * time.Hour
	}
	c.ChannelsMax = 3
	switch strings.ToLower(os.Getenv("VAULT_IPTV")) {
	case "", "off", "0", "false", "no":
	case "on", "1", "true", "yes":
		c.IPTV = true
	default:
		return c, fmt.Errorf("VAULT_IPTV: %q is not on or off", os.Getenv("VAULT_IPTV"))
	}
	if err := c.loadDiscovery(); err != nil {
		return c, err
	}
	if v := os.Getenv("VAULT_CHANNELS_MAX"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return c, fmt.Errorf("VAULT_CHANNELS_MAX: %q is not a count", v)
		}
		c.ChannelsMax = n
	}
	var err error
	if c.TrustedNets, err = ParsePrefixes(os.Getenv("VAULT_TRUSTED_NETS")); err != nil {
		return c, fmt.Errorf("VAULT_TRUSTED_NETS: %w", err)
	}
	if c.TrustedProxies, err = ParsePrefixes(os.Getenv("VAULT_TRUSTED_PROXIES")); err != nil {
		return c, fmt.Errorf("VAULT_TRUSTED_PROXIES: %w", err)
	}
	if c.TrustedHosts, err = ParseHosts(os.Getenv("VAULT_TRUSTED_HOSTS")); err != nil {
		return c, fmt.Errorf("VAULT_TRUSTED_HOSTS: %w", err)
	}
	c.ImportDir = env("VAULT_IMPORT_DIR", "/import")
	if v := os.Getenv("VAULT_IMPORT_PATHS"); v != "" {
		if c.ImportPaths, err = mediaimport.ParsePathMap(v); err != nil {
			return c, fmt.Errorf("VAULT_IMPORT_PATHS: %w", err)
		}
		c.importPathsSet = true
	} else {
		c.ImportPaths = c.defaultImportPaths()
	}
	if err := c.loadAcquisition(); err != nil {
		return c, err
	}
	c.ExternalEnv = map[extsvc.ID]bool{}
	switch v := strings.TrimSpace(os.Getenv("VAULT_LRCLIB_URL")); {
	case strings.EqualFold(v, "off"):
		c.LRCLibURL, c.ExternalEnv[extsvc.Lyrics] = "", false
	case strings.EqualFold(v, "on"):
		c.LRCLibURL, c.ExternalEnv[extsvc.Lyrics] = DefaultLRCLibURL, true
	case v != "":
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return c, errors.New("VAULT_LRCLIB_URL: неверный адрес")
		}
		c.LRCLibURL, c.ExternalEnv[extsvc.Lyrics] = strings.TrimRight(v, "/"), true
	default:
		c.LRCLibURL = DefaultLRCLibURL
	}
	switch v := strings.TrimSpace(os.Getenv("VAULT_WIKIDATA_BASEURL")); {
	case strings.EqualFold(v, "off"):
		c.WikidataURL, c.ExternalEnv[extsvc.Wikidata] = "", false
	case strings.EqualFold(v, "on"):
		c.WikidataURL, c.ExternalEnv[extsvc.Wikidata] = DefaultWikidataURL, true
	case v != "":
		c.WikidataURL, c.ExternalEnv[extsvc.Wikidata] = v, true
	default:
		c.WikidataURL = DefaultWikidataURL
	}
	switch v := strings.TrimSpace(os.Getenv("VAULT_IMDB_RATINGS_URL")); {
	case strings.EqualFold(v, "off"):
		c.IMDbRatingsURL, c.ExternalEnv[extsvc.IMDb] = "", false
	case strings.EqualFold(v, "on"):
		c.IMDbRatingsURL, c.ExternalEnv[extsvc.IMDb] = DefaultIMDbRatingsURL, true
	case v != "":
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return c, errors.New("VAULT_IMDB_RATINGS_URL: неверный адрес")
		}
		c.IMDbRatingsURL, c.ExternalEnv[extsvc.IMDb] = v, true
	default:
		c.IMDbRatingsURL = DefaultIMDbRatingsURL
	}
	c.PublicURL = strings.TrimRight(strings.TrimSpace(os.Getenv("VAULT_PUBLIC_URL")), "/")
	switch v := strings.TrimRight(strings.TrimSpace(os.Getenv("VAULT_TOGETHER_RTC_URL")), "/"); {
	case v == "", strings.EqualFold(v, "off"):
	default:
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return c, errors.New("VAULT_TOGETHER_RTC_URL: need an http(s) address or off")
		}
		c.TogetherRTCURL = v
	}
	c.VocleanDecoderMemoryPct = 10
	if v := strings.TrimSpace(os.Getenv("VAULT_VOCLEAN_DECODER_MEMORY")); v != "" {
		n, err := strconv.Atoi(strings.TrimSuffix(v, "%"))
		if err != nil || n < 1 || n > 90 {
			return c, errors.New("VAULT_VOCLEAN_DECODER_MEMORY: need a percent from 1 to 90")
		}
		c.VocleanDecoderMemoryPct = n
	}
	c.SegmentsOnline = true
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("VAULT_SEGMENTS_ONLINE"))); v {
	case "":
	case "on", "1", "true", "yes":
		c.ExternalEnv[extsvc.Segments] = true
	case "off", "0", "false", "no":
		c.SegmentsOnline, c.ExternalEnv[extsvc.Segments] = false, false
	default:
		return c, fmt.Errorf("VAULT_SEGMENTS_ONLINE: unknown value %q", v)
	}
	switch c.HWAccel {
	case "auto", "qsv", "vaapi", "nvenc", "videotoolbox", "none":
	default:
		return c, fmt.Errorf("VAULT_HWACCEL: unknown value %q", c.HWAccel)
	}
	return c, nil
}

// defaultImportPaths: where Kavita and Audiobookshelf keep the books, mapped
// to the book folders.
func (c Config) defaultImportPaths() mediaimport.PathMap {
	return mediaimport.PathMap{
		{From: "/books/ebooks", To: c.Abs(c.EbooksDir)},
		{From: "/books/manga", To: c.Abs(c.ComicsDir)},
		{From: "/audiobooks", To: c.Abs(c.AudiobooksDir)},
		{From: "/ebooks", To: c.Abs(c.EbooksDir)},
	}
}

// Abs resolves a path relative to MediaRoot (absolute paths are returned as is).
func (c Config) Abs(rel string) string {
	if filepath.IsAbs(rel) {
		return rel
	}
	return filepath.Join(c.MediaRoot, rel)
}

// AddonsCoreURL is where addons reach the server: the host Listen is
// bound to (loopback when it is empty or unspecified, 0.0.0.0 or ::)
// and its port.
func (c Config) AddonsCoreURL() string {
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		host, port = "", "8420"
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}
