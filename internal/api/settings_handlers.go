package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/antresol-app/antresol/internal/channels"
	"log"
	"net/http"
	"reflect"
	"strings"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/lang"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/publicurl"
	"github.com/antresol-app/antresol/internal/releaseprefs"
	"github.com/antresol-app/antresol/internal/subtitles"
	"github.com/go-chi/chi/v5"
)

// appSettingsKey stores AppSettings in the settings table (the full
// build's release preferences live under indexer's own key).
const appSettingsKey = "app_settings"

// AppSettings are the server settings outside release preferences.
type AppSettings struct {
	// appSettingsFull: the sources build's own settings (settings_full.go);
	// none in the core build.
	appSettingsFull
	// RemoteQuality is «Качество вне дома»: the cap of «Авто» playback
	// outside the home network (original | 1080 | 720 | 480).
	RemoteQuality string `json:"remoteQuality"`
	// RemoteMusic is «Музыка вне дома»: lossless (the original) | high
	// (AAC 256 кбит/с) | low (AAC 128 кбит/с).
	RemoteMusic string `json:"remoteMusic"`
	// AutoSubtitles: look for missing subtitles on OpenSubtitles (on by
	// default); SubtitleLangs are the languages wanted ("ru", "en").
	AutoSubtitles bool     `json:"autoSubtitles"`
	SubtitleLangs []string `json:"subtitleLangs"`
	// Languages are «Языки»: the viewer's languages, best first (lang
	// codes). Every other language choice offers only these.
	Languages []string `json:"languages"`
	// MetadataLanguage is «Язык метаданных»: the language of the library's
	// stored metadata (titles, overviews, genres from TMDB), applied to
	// future scans and enrichment: ru (default) | en.
	MetadataLanguage string `json:"metadataLanguage"`
	// Mail is «Отправка на Kindle» (kindle_handlers.go).
	Mail MailSettings `json:"mail"`
	// Trickplay is «Превью при перемотке»: the server makes the scrub
	// previews of the library's videos in the background (on by default;
	// off stops making them, those made still show).
	Trickplay bool `json:"trickplay"`
	// TrickplayBudgetGB is «Место для превью»: the most the previews take
	// (the least recently viewed go first); 10 GB by default.
	TrickplayBudgetGB int `json:"trickplayBudgetGB"`
	// KidRequests is «Запросы детей»: kid profiles may ask for titles the
	// library lacks (kid_requests.go; on by default, and only where the
	// server has a TMDB key to ask about).
	KidRequests bool `json:"kidRequests"`
	// TVRememberProfiles is «Вход на ТВ»: false, «Спрашивать при каждой смене
	// профиля»; true, «Помнить всех, кто входил на этом ТВ». A TV reads it
	// before anyone is signed in (GET /api/auth/tv-signin, tv_signin.go);
	// off by default.
	TVRememberProfiles bool `json:"tvRememberProfiles"`
	// AddonsAutoUpdate is «Обновлять расширения автоматически»: the server
	// installs the addons' newer releases by itself (addons.AutoUpdate);
	// off by default.
	AddonsAutoUpdate bool `json:"addonsAutoUpdate"`
	// AI is «ИИ-помощник» (ai_settings.go): the language models (light,
	// medium, powerful) the AI tasks ask; empty: the server's VAULT_LLM_*
	// or none.
	AI AISettings `json:"ai"`
	// STT is «Распознавание речи» as it was stored before it became speech
	// entries of AI's list (stt_settings.go): migrated into the list on read
	// and empty from then on; answers carry one made from the entries for a
	// release.
	STT STTSettings `json:"stt"`
	// PublicURL is «Адрес сервера»: how browsers and the apps reach the
	// server from outside the home network ("" none); VAULT_PUBLIC_URL wins
	// over it. The links of letters and Shikimori's redirect URI are on it.
	PublicURL string `json:"publicUrl,omitempty"`
}

// defaultTrickplayBudgetGB: «Место для превью» when unset.
const defaultTrickplayBudgetGB = 10

func validTrickplayBudget(gb int) bool { return gb >= 1 && gb <= 1000 }

// TrickplayBudgetBytes is «Место для превью» in bytes (10 GB when unset).
func (s AppSettings) TrickplayBudgetBytes() int64 {
	gb := s.TrickplayBudgetGB
	if !validTrickplayBudget(gb) {
		gb = defaultTrickplayBudgetGB
	}
	return int64(gb) * 1e9 // decimal, as every size is shown
}

// validMetadataLanguage: ru | en ("" in a request keeps the stored one).
func validMetadataLanguage(l string) bool { return l == i18n.RU || l == i18n.EN }

// MetadataLanguageOrDefault is MetadataLanguage, ru when unset or unknown.
func (s AppSettings) MetadataLanguageOrDefault() string {
	if validMetadataLanguage(s.MetadataLanguage) {
		return s.MetadataLanguage
	}
	return i18n.RU
}

// defaultLanguages: Russian, then English.
var defaultLanguages = []string{"ru", "en"}

func validSubtitleLangs(l []string) bool { return lang.Valid(l, 1) }

// LanguagesOrDefault is Languages, Russian and English when unset.
func (s AppSettings) LanguagesOrDefault() []string {
	if lang.Valid(s.Languages, 1) {
		return s.Languages
	}
	return append([]string(nil), defaultLanguages...)
}

// withSubtitleDefaults: defaults that say nothing about subtitles (no
// languages) mean automatic subtitles on, in Russian and English.
func (s AppSettings) withSubtitleDefaults() AppSettings {
	if s.SubtitleLangs == nil {
		s.AutoSubtitles = true
		s.SubtitleLangs = append([]string(nil), subtitles.DefaultLangs...)
	}
	return s
}

// SubtitleSettings is what subtitles.Auto needs: the languages and whether
// it is on (the defaults when nothing valid is stored).
func (s AppSettings) SubtitleSettings() (langs []string, enabled bool) {
	if !validSubtitleLangs(s.SubtitleLangs) {
		return append([]string(nil), subtitles.DefaultLangs...), s.AutoSubtitles
	}
	return s.SubtitleLangs, s.AutoSubtitles
}

// remoteMusicKbps maps «Музыка вне дома» to a bitrate cap (0 = original).
var remoteMusicKbps = map[string]int{"lossless": 0, "high": 256, "low": 128}

const defaultRemoteMusic = "high"

func validRemoteMusic(q string) bool { _, ok := remoteMusicKbps[q]; return ok }

// RemoteMusicOrDefault is RemoteMusic, "high" when unset or unknown.
func (s AppSettings) RemoteMusicOrDefault() string {
	if validRemoteMusic(s.RemoteMusic) {
		return s.RemoteMusic
	}
	return defaultRemoteMusic
}

// RemoteMusicKbps is the music bitrate cap outside the home network
// (0 = the original).
func (s AppSettings) RemoteMusicKbps() int { return remoteMusicKbps[s.RemoteMusicOrDefault()] }

// RemoteQualityOrDefault is RemoteQuality, 1080p when unset or unknown.
func (s AppSettings) RemoteQualityOrDefault() string {
	if validRemoteQuality(s.RemoteQuality) {
		return s.RemoteQuality
	}
	return defaultRemoteQuality
}

// LoadAppSettings reads the stored settings over defaults (main applies them
// at startup).
func LoadAppSettings(ctx context.Context, conn *sql.DB, defaults AppSettings) (AppSettings, error) {
	defaults = defaults.withSubtitleDefaults()
	defaults.appSettingsFull = defaults.withDefaults()
	defaults.Trickplay = true // stored settings without the field: on
	defaults.KidRequests = true
	defaults.TrickplayBudgetGB = defaultTrickplayBudgetGB
	s := defaults
	found, err := db.GetJSON(ctx, conn, appSettingsKey, &s)
	if err != nil {
		return defaults, err
	}
	if !found {
		return s, nil
	}
	if !validSubtitleLangs(s.SubtitleLangs) {
		s.SubtitleLangs = defaults.SubtitleLangs
	}
	s.AI = s.AI.migrated()                              // a row of one endpoint, from before the list
	s.AI, s.STT = s.AI.migrateSTT(s.STT), STTSettings{} // the speech service of before the list's speech entries
	return s, nil
}

// saveAppSettings writes s over the stored row. app_settings is one JSON
// object shared by every build that opens the database (core, the full
// build, later packs), each defining part of it: the keys this build's
// AppSettings does not define are kept as stored, so saving on core does
// not wipe the sources build's settings. Keys this build does define are
// written as s has them, so an omitempty one left out is cleared.
func saveAppSettings(ctx context.Context, conn *sql.DB, s AppSettings) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil) // immediate: the read and the write are one step
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stored, _, err := db.GetSetting(ctx, tx, appSettingsKey)
	if err != nil {
		return err
	}
	if raw, err = mergeForeignKeys([]byte(stored), raw, appSettingsKeys); err != nil {
		return err
	}
	if err = db.PutSetting(ctx, tx, appSettingsKey, string(raw)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	afterSaveAppSettings(conn)
	return nil
}

// appSettingsKeys are the top-level keys of app_settings this build owns.
var appSettingsKeys = ownedKeys(reflect.TypeOf(AppSettings{}))

// mergeForeignKeys returns raw (a JSON object) plus the keys of stored
// that are not in owned. A stored row that is not a JSON object is
// replaced (no build could read it).
func mergeForeignKeys(stored, raw []byte, owned map[string]bool) ([]byte, error) {
	var old map[string]json.RawMessage
	if len(stored) == 0 || json.Unmarshal(stored, &old) != nil {
		return raw, nil
	}
	var cur map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cur); err != nil {
		return nil, err
	}
	n := len(cur)
	for k, v := range old {
		if _, set := cur[k]; !owned[k] && !set {
			cur[k] = v
		}
	}
	if len(cur) == n {
		return raw, nil
	}
	return json.Marshal(cur)
}

// ownedKeys are the JSON names of struct type t's fields as
// encoding/json writes them (embedded structs' fields promoted,
// omitempty ones included, "-" and unexported fields left out).
func ownedKeys(t reflect.Type) map[string]bool {
	keys := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			for k := range ownedKeys(f.Type) {
				keys[k] = true
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		keys[name] = true
	}
	return keys
}

// settingsView is GET/PUT /api/settings: one flat object, one field per
// row of the «Настройки» screen.
type settingsView struct {
	// settingsViewFull: the sources build's rows (release preferences).
	settingsViewFull
	AppSettings
	// Studios: «Любимые озвучки» in order, best first (release
	// preferences, both editions); a PUT without them keeps the stored ones.
	Studios []string `json:"studios"`
	// SubtitlesAvailable: an OpenSubtitles key is set (response only).
	SubtitlesAvailable bool `json:"subtitlesAvailable"`
	// MailPasswordSet: a mail password is stored (response only; the password
	// itself is never sent back).
	MailPasswordSet bool `json:"mailPasswordSet"`
	// AIKeySet: an API key of «ИИ-помощник» is stored (response only);
	// AIFromEnv: the server has VAULT_LLM_* (its model): the choice «Сервер»
	// of the page, used while no address is set here and AI is not Off
	AIKeySet  bool   `json:"aiKeySet"`
	AIFromEnv string `json:"aiFromEnv,omitempty"`
	// STTKeySet: an API key of «Распознавание речи» is stored (response
	// only); STTFromEnv: the server has VAULT_STT_* (its model): the choice
	// «Сервер» there, used while no provider is chosen
	STTKeySet  bool   `json:"sttKeySet"`
	STTFromEnv string `json:"sttFromEnv,omitempty"`
	// TranscodingName: what transcodes video now («Перекодирование»'s
	// summary; response only, the settings are /api/settings/transcoding)
	TranscodingName string `json:"transcodingName,omitempty"`
	// PublicURLFromEnv: the server's VAULT_PUBLIC_URL, which is the address
	// whatever is saved here (response only; "" when unset)
	PublicURLFromEnv string `json:"publicUrlFromEnv,omitempty"`
}

type settingsAPI struct {
	db       *sql.DB
	defaults AppSettings
	apply    func(AppSettings)
	// subtitles: an OpenSubtitles client is configured
	subtitles bool
	// prefs: the release preferences (the studios here)
	prefs releaseprefs.Store
	// settingsFull: where the sources build keeps release preferences
	settingsFull
	// accel: the transcodes' hardware (the summary of «Перекодирование»)
	accel *media.Accel
	// public: the server's public address (VAULT_PUBLIC_URL; nil: none)
	public *publicurl.Address
	// transcripts is told of new models (nil: none)
	transcripts Transcripts
}

func newSettingsAPI(deps Deps) *settingsAPI {
	return &settingsAPI{db: deps.DB, defaults: deps.SettingsDefaults, apply: deps.ApplySettings,
		subtitles: deps.Subtitles != nil, prefs: releaseprefs.Store{DB: deps.DB}, settingsFull: newSettingsFull(deps), accel: deps.Accel,
		public: deps.PublicAddress, transcripts: deps.Transcripts}
}

func mountSettings(r chi.Router, s *settingsAPI) {
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAdmin)
		r.Get("/api/settings", s.get)
		r.Put("/api/settings", s.put)
		r.Post("/api/settings/ai/test", s.testAI)
		r.Post("/api/settings/ai/models", s.modelsAI)
	})
}

func (s *settingsAPI) load(ctx context.Context) (settingsView, error) {
	app, err := LoadAppSettings(ctx, s.db, s.defaults)
	if err != nil {
		return settingsView{}, err
	}
	app.RemoteQuality = app.RemoteQualityOrDefault()
	app.RemoteMusic = app.RemoteMusicOrDefault()
	app.MetadataLanguage = app.MetadataLanguageOrDefault()
	v := settingsView{AppSettings: app, SubtitlesAvailable: s.subtitles}
	v.Languages = app.LanguagesOrDefault()
	v.MailPasswordSet = app.Mail.Password != ""
	v.Mail = app.Mail.normalized()
	v.Mail.Password = ""
	env := channels.LLMFromEnv()
	v.AI = aiRuntimeFor(s.db).view(app.AI, env)
	for _, e := range v.AI.List {
		v.AIKeySet = v.AIKeySet || (e.KeySet && !e.Env)
	}
	if env != nil {
		v.AIFromEnv = env.Model
	}
	v.STT, v.STTKeySet, v.STTFromEnv = legacySTT(v.AI.List)
	if s.accel != nil {
		v.TranscodingName = media.HWName(s.accel.Mode())
	}
	v.PublicURLFromEnv = s.public.Env()
	if v.Studios, err = s.prefs.Studios(ctx); err != nil {
		return settingsView{}, err
	}
	if v.Studios == nil {
		v.Studios = []string{}
	}
	if err := s.loadFull(ctx, &v); err != nil {
		return settingsView{}, err
	}
	return v, nil
}

func (s *settingsAPI) get(w http.ResponseWriter, r *http.Request) {
	v, err := s.load(r.Context())
	if err != nil {
		internalErr(w, r, "settings", err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// validate returns a Russian message for an invalid value.
func (v settingsView) validate() string {
	if msg := v.validateFull(); msg != "" {
		return msg
	}
	if _, err := releaseprefs.CleanStudios(v.Studios); err != nil {
		return err.Error()
	}
	switch {
	case v.RemoteQuality != "" && !validRemoteQuality(v.RemoteQuality):
		return "Выберите качество вне дома: оригинал, 1080p, 720p или 480p"
	case v.RemoteMusic != "" && !validRemoteMusic(v.RemoteMusic):
		return "Неизвестное качество музыки"
	case !validSubtitleLangs(v.SubtitleLangs):
		return "Неизвестный язык субтитров"
	case !lang.Valid(v.Languages, 1):
		return "Выберите хотя бы один язык"
	case v.MetadataLanguage != "" && !validMetadataLanguage(v.MetadataLanguage):
		return "Выберите язык метаданных: русский или английский"
	case v.TrickplayBudgetGB != 0 && !validTrickplayBudget(v.TrickplayBudgetGB):
		return "Место для превью — от 1 до 1000 ГБ"
	}
	if _, ok := publicurl.Normalize(v.PublicURL); !ok {
		return "Адрес сервера — ссылка вида https://media.example.org"
	}
	if msg := v.Mail.validate(); msg != "" {
		return msg
	}
	return v.AI.validate()
}

// fitLanguages makes every language choice a subset of Languages in its
// order: subtitles keep at least the first language (the sources build's
// choices: fitLanguagesFull).
func (v *settingsView) fitLanguages() {
	v.SubtitleLangs = lang.Ordered(v.SubtitleLangs, v.Languages)
	if len(v.SubtitleLangs) == 0 {
		v.SubtitleLangs = []string{v.Languages[0]}
	}
	v.fitLanguagesFull()
}

func (s *settingsAPI) put(w http.ResponseWriter, r *http.Request) {
	// A client that does not know the subtitle fields keeps the stored ones.
	stored, err := LoadAppSettings(r.Context(), s.db, s.defaults)
	if err != nil {
		internalErr(w, r, "settings", err)
		return
	}
	cur, err := s.load(r.Context())
	if err != nil {
		internalErr(w, r, "settings", err)
		return
	}
	// the subtitle and language fields a client leaves out keep the stored
	// values
	var v settingsView
	v.AppSettings = stored
	v.Languages = stored.LanguagesOrDefault()
	v.Studios = cur.Studios
	v.keepFull(cur)
	v.AI = AISettings{} // a PUT without «ИИ-помощник» keeps the stored one (below)
	v.Mail.Password = ""
	if !decode(w, r, &v) {
		return
	}
	v.completeFull(cur)
	// an empty password keeps the stored one (answers never carry it) while
	// the server is the same: a password is never sent to another host. No
	// login means no account, and no password left behind
	v.Mail = v.Mail.normalized()
	if v.Mail.Password == "" && strings.EqualFold(v.Mail.Host, stored.Mail.normalized().Host) {
		v.Mail.Password = stored.Mail.Password
	}
	if v.Mail.Username == "" {
		v.Mail.Password = ""
	}
	// the list as the client sent it, each entry's key kept (the same entry,
	// the same host) when the field came empty
	if v.AI.isZero() {
		v.AI = stored.AI
	} else {
		v.AI = v.AI.merged(stored.AI, channels.LLMFromEnv())
	}
	v.STT = STTSettings{} // the old field is read-only (the list's speech entries are the setting)
	if msg := v.validate(); msg != "" {
		writeErr(w, r, http.StatusBadRequest, msg)
		return
	}
	v.fitLanguages()
	v.PublicURL, _ = publicurl.Normalize(v.PublicURL)
	ctx := r.Context()
	// app_settings first: the release prefs are validated above, so their
	// write failing is unlikely, and a stored value is never lost.
	if err := saveAppSettings(ctx, s.db, v.AppSettings); err != nil {
		internalErr(w, r, "settings save", err)
		return
	}
	if err := s.prefs.SetStudios(ctx, v.Studios); err != nil {
		internalErr(w, r, "settings studios", err)
		return
	}
	if !s.saveFull(w, r, v) {
		return
	}
	if s.apply != nil {
		s.apply(v.AppSettings)
	}
	if s.transcripts != nil && !v.AI.asksTheSame(stored.AI) {
		// what failed with the models before is tried again; the save stands
		// whatever this says
		if err := s.transcripts.Reconfigured(ctx); err != nil {
			log.Printf("settings: transcripts: %v", err)
		}
	}
	out, err := s.load(ctx)
	if err != nil {
		internalErr(w, r, "settings", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
