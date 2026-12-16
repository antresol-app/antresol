package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strconv"

	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/release"
	"github.com/antresol-app/antresol/internal/screentime"
)

// copyOptions is GET /api/device-copies/options: what a device copy of a
// file at a quality would carry, for the app to offer a choice of audio
// tracks (POST /api/device-copies' audio) with the size of each.
type copyOptions struct {
	FileID     int64             `json:"fileId"`
	DurationMs int64             `json:"durationMs"`
	Quality    qualityInfo       `json:"quality"`
	Video      copyVideoOption   `json:"video"`
	Audio      []copyAudioOption `json:"audio"`
}

// copyVideoOption is the copy's video: copied as it is or re-encoded at
// Height, and its estimated size.
type copyVideoOption struct {
	Copy   bool  `json:"copy"`
	Height int   `json:"height"`
	Bytes  int64 `json:"bytes"`
}

// copyAudioOption is an audio track a copy may carry: Index (and Src for
// an external one, 2000+) name it in the request. Lang is the ISO 639-2
// code and Title the name its track in the copy is tagged with ("und",
// "": none known). Copy: carried as it is, else AAC stereo; Bytes its
// estimated size in the copy. Preferred: the copy carries it when the
// request names no track (the profile's usual choice); Original: it is
// in the title's original language.
type copyAudioOption struct {
	Index     int    `json:"index"`
	Src       string `json:"src,omitempty"`
	External  bool   `json:"external,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Codec     string `json:"codec"`
	Channels  int    `json:"channels"`
	Lang      string `json:"lang"`
	Title     string `json:"title,omitempty"`
	Studio    string `json:"studio,omitempty"`
	Copy      bool   `json:"copy"`
	Bytes     int64  `json:"bytes"`
	Preferred bool   `json:"preferred"`
	Original  bool   `json:"original"`
}

func (h *lib) deviceCopyOptions(w http.ResponseWriter, r *http.Request) {
	if h.DeviceCopies == nil {
		writeErr(w, r, http.StatusServiceUnavailable, "Перекодирование недоступно")
		return
	}
	fileID, err := strconv.ParseInt(r.URL.Query().Get("fileId"), 10, 64)
	if err != nil || fileID <= 0 {
		writeErr(w, r, http.StatusBadRequest, "Неверный id")
		return
	}
	quality := r.URL.Query().Get("quality")
	if quality == "" {
		quality = qualityAuto
	}
	if _, ok := qualityCaps[quality]; !ok && quality != qualityAuto && quality != qualityOriginal {
		writeErr(w, r, http.StatusBadRequest, "Неизвестное качество")
		return
	}
	f, it, ok := h.fileByID(w, r, fileID)
	if !ok {
		return
	}
	if c, ok := screentime.CategoryOf(it.Kind); ok && h.ScreenTime.Restricted(r.Context(), userOf(r), c) {
		writeScreenTime(w, &screentime.Refusal{Reason: "download", Message: i18n.T(r.Context(), copyOff)})
		return
	}
	st, err := os.Stat(f.Path)
	if err != nil || st.IsDir() {
		writeErr(w, r, http.StatusNotFound, "Файл пропал с диска")
		return
	}
	p, err := h.probe(r.Context(), f)
	if err != nil {
		internalErr(w, r, "probe "+f.Path, err)
		return
	}
	caps, q := h.playbackCaps(r, media.ClientCaps{}, quality)
	offered := h.externalAudio(r.Context(), f, p.DurationMs, p.StartMs)
	def := media.PlanDeviceCopy(p, nil, 0, 0, -1).AudioIndex
	cleaned := h.preferredCleaned(r.Context(), userOf(r).ID, def, offered)
	orig := media.Lang639_2(h.origLang(r.Context(), it))
	lang := i18n.FromContext(r.Context())

	pl := media.PlanDeviceCopy(p, nil, caps.MaxHeight, caps.MaxBitrate, -1).WithDolbyVision(p, withAppDVProfiles(r, media.ClientCaps{}).DVProfiles)
	out := copyOptions{FileID: f.ID, DurationMs: p.DurationMs, Quality: q, Audio: []copyAudioOption{},
		Video: copyVideoOption{Copy: pl.VideoCopy, Height: pl.SourceHeight, Bytes: media.DeviceCopyVideoBytes(p, pl, st.Size())}}
	if !pl.VideoCopy && pl.TargetHeight > 0 {
		out.Video.Height = pl.TargetHeight
	}
	for _, a := range p.Audio {
		t, _ := media.DeviceCopyFileAudio(p, a.Index)
		o := copyAudioOption{Index: a.Index, Codec: a.Codec, Channels: a.Channels, Lang: media.Lang639_2(t.Lang), Title: t.Title,
			Copy: t.Copy, Bytes: media.DeviceCopyAudioBytes(a, t.Copy, p.DurationMs, 0), Preferred: cleaned < 0 && a.Index == def}
		if s := release.Studios(a.Title); len(s) > 0 {
			o.Studio = s[0]
		}
		o.Original = orig != "und" && o.Lang == orig
		out.Audio = append(out.Audio, o)
	}
	for i, e := range offered {
		t := media.DeviceCopyExternalAudio(e.media(), lang)
		var size int64
		if fs, err := os.Stat(e.path); err == nil {
			size = fs.Size()
		}
		o := copyAudioOption{Index: externalAudioBase + i, Src: e.src, External: true, Kind: e.kind, Codec: e.stream.Codec,
			Channels: e.stream.Channels, Lang: media.Lang639_2(t.Lang), Title: t.Title, Studio: e.studio, Copy: t.Copy,
			Bytes: media.DeviceCopyAudioBytes(e.stream, t.Copy, p.DurationMs, size), Preferred: i == cleaned}
		o.Original = orig != "und" && o.Lang == orig
		out.Audio = append(out.Audio, o)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// origLang is the original language of it's title (ISO 639-1, the
// metadata's orig_lang): its own, else its season's or show's; "" unknown.
func (h *lib) origLang(ctx context.Context, it library.Item) string {
	for range 3 {
		var m struct {
			OrigLang string `json:"orig_lang"`
		}
		if it.MetaJSON != "" && json.Unmarshal([]byte(it.MetaJSON), &m) == nil && m.OrigLang != "" {
			return m.OrigLang
		}
		if it.ParentID == 0 {
			return ""
		}
		var err error
		if it, err = h.Library.Item(ctx, it.ParentID); err != nil {
			return ""
		}
	}
	return ""
}
