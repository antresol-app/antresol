package api

// «Семья»: the other profiles' progress on an item's page, «Продолжить с
// места …» (another profile's position becomes the caller's own) and the
// Home shelf «Семья смотрит».
//
// Who sees whom: an adult (or admin) sees every other profile, adults and
// kids, except one that hides its progress (users.hide_progress, «Скрывать
// мой прогресс от семьи»); a kid sees nobody's, and a kid's own setting is
// the admin's to change. Everything is read on a page the caller can
// already open (episodes inherit the series rating, comic volumes are
// checked one by one), so the view never names a title the caller may not
// see. Every write goes to the caller's own progress row only.

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/progress"
)

// FamilyMember is one other profile's place in an item. ItemID is where
// the position is: the movie, book, audiobook, the episode of a series or
// the volume of a comic. For a series or comic, Done/Total count its
// finished (regular) episodes or volumes, Next says ItemID is the one
// after the last finished (not started: PositionMs 0), and Finished that
// everything is done.
type FamilyMember struct {
	UserID int64  `json:"userId"`
	Name   string `json:"name"`
	// OwnerName: a device's managed account names its person («Гостиная ·
	// Папа»); absent for a person's own profile.
	OwnerName  string  `json:"ownerName,omitempty"`
	Avatar     string  `json:"avatar"`
	Photo      string  `json:"photo,omitempty"` // auth.User.Photo: absent without one
	IsKid      bool    `json:"isKid"`
	ItemID     int64   `json:"itemId"`
	PositionMs int64   `json:"positionMs"`
	DurationMs int64   `json:"durationMs"`
	Fraction   float64 `json:"fraction"` // 0..1 of ItemID
	Finished   bool    `json:"finished"`
	Locator    string  `json:"locator,omitempty"`
	UpdatedAt  string  `json:"updatedAt"`
	Season     int     `json:"season,omitempty"`
	Episode    int     `json:"episode,omitempty"`
	Volume     float64 `json:"volume,omitempty"`
	Title      string  `json:"title,omitempty"` // the episode's or volume's
	Page       int     `json:"page,omitempty"`  // a "page:N" locator: N
	Pages      int     `json:"pages,omitempty"`
	Next       bool    `json:"next,omitempty"`
	Done       int     `json:"done,omitempty"`
	Total      int     `json:"total,omitempty"`
	// AddonID: the place of a title outside the library is the addon's (the
	// title page's family.of); ItemID is 0 there.
	AddonID string `json:"addonId,omitempty"`
}

// familyKinds are the kinds with a family view (everything with progress
// but music).
var familyKinds = []string{library.KindMovie, library.KindSeries, library.KindSeason, library.KindEpisode,
	library.KindBook, library.KindAudiobook, library.KindComic, library.KindComicVolume}

// adoptKinds hold a position of their own.
var adoptKinds = map[string]bool{library.KindMovie: true, library.KindEpisode: true, library.KindBook: true,
	library.KindAudiobook: true, library.KindComicVolume: true}

// family is whose progress u may see: nobody for a kid; else every other
// profile that does not hide its progress, and the devices' managed
// accounts (an owner's own always, others' as their owner hides or not).
// On a device with a separate history (auth.HistoryID) the caller's own
// profile is family too, and the device's account is not.
func (h *lib) family(ctx context.Context, u auth.User) ([]auth.User, error) {
	if u.IsKid || h.Users == nil {
		return nil, nil
	}
	all, err := h.Users.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	hid := auth.HistoryID(ctx)
	var out []auth.User
	for _, o := range all {
		own := o.ID == u.ID || o.OwnerID == u.ID
		if o.ID != hid && (own || !o.HideProgress) {
			out = append(out, o)
		}
	}
	return out, nil
}

// onlineFamily is the profiles whose own records in an addon u may see
// (family.of, family.recent): u's family view (family; for a Family profile
// its members), without u itself, a profile that hides its progress, a kid
// (online is closed to kids), a managed account (its history is never read),
// a service profile and one without a uid. The caller names only these
// profiles to an addon: what the addon sends for any other is dropped.
func (h *lib) onlineFamily(ctx context.Context, u auth.User) ([]auth.User, error) {
	if u.IsKid || h.Users == nil {
		return nil, nil
	}
	var from []auth.User
	if u.IsFamily {
		ids, err := h.Users.FamilyMembers(ctx, u.ID)
		if err != nil || len(ids) == 0 {
			return nil, err
		}
		all, err := h.Users.ListAll(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range all {
			if containsID(ids, o.ID) {
				from = append(from, o)
			}
		}
	} else {
		var err error
		if from, err = h.family(ctx, u); err != nil {
			return nil, err
		}
	}
	var out []auth.User
	for _, o := range from {
		if o.ID == u.ID || o.HideProgress || o.IsKid || o.OwnerID != 0 || o.Service || o.UID == "" {
			continue
		}
		out = append(out, o)
	}
	return out, nil
}

func uidsOf(us []auth.User) []string {
	out := make([]string, 0, len(us))
	for _, u := range us {
		out = append(out, u.UID)
	}
	return out
}

func userIDs(us []auth.User) []int64 {
	ids := make([]int64, 0, len(us))
	for _, u := range us {
		ids = append(ids, u.ID)
	}
	return ids
}

// familyProgress: GET /api/items/{id}/family → {"members": [...]}, most
// recent first; empty for a kid and when nobody else has progress there.
func (h *lib) familyProgress(w http.ResponseWriter, r *http.Request) {
	it, ok := h.itemParam(w, r, "id")
	if !ok {
		return
	}
	if !contains(familyKinds, it.Kind) {
		writeErr(w, r, http.StatusBadRequest, "Прогресс для этого элемента не сохраняется")
		return
	}
	ctx := r.Context()
	members, err := h.familyMembers(ctx, userOf(r), it)
	if err != nil {
		internalErr(w, r, "family", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"members": members})
}

func contains(ks []string, k string) bool {
	for _, x := range ks {
		if x == k {
			return true
		}
	}
	return false
}

// familyMembers is the family view of it for u (see familyProgress).
func (h *lib) familyMembers(ctx context.Context, u auth.User, it library.Item) ([]FamilyMember, error) {
	out := []FamilyMember{}
	fam, err := h.family(ctx, u)
	if err != nil || len(fam) == 0 {
		return out, err
	}
	switch it.Kind {
	case library.KindSeries, library.KindSeason:
		seriesID := it.ID
		if it.Kind == library.KindSeason {
			seriesID = it.ParentID
		}
		eps, err := h.seriesEpisodes(ctx, seriesID)
		if err != nil {
			return nil, err
		}
		out, err = h.familyOfSet(ctx, fam, eps, func(uid int64, finished map[int64]bool, last library.Item) (int64, bool, error) {
			return h.Progress.OwnNextEpisode(ctx, uid, seriesID)
		}, func(e library.Item) bool { return e.SeasonNo > 0 })
		if err != nil {
			return nil, err
		}
	case library.KindComic:
		vols, err := h.Library.Volumes(ctx, it.ID)
		if err != nil {
			return nil, err
		}
		visible := vols[:0:0]
		for _, v := range vols {
			if ok, err := h.allowed(ctx, u, v); err != nil {
				return nil, err
			} else if ok {
				visible = append(visible, v)
			}
		}
		out, err = h.familyOfSet(ctx, fam, visible, func(_ int64, finished map[int64]bool, last library.Item) (int64, bool, error) {
			// the first unread volume after the last one read
			after := false
			for _, v := range visible {
				if after && !finished[v.ID] {
					return v.ID, true, nil
				}
				after = after || v.ID == last.ID
			}
			return 0, false, nil
		}, func(library.Item) bool { return true })
		if err != nil {
			return nil, err
		}
	default:
		entries, err := h.Progress.Of(ctx, userIDs(fam), []int64{it.ID}, true)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			o := findUser(fam, e.UserID)
			out = append(out, h.member(o, e, it))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out, nil
}

func findUser(us []auth.User, id int64) auth.User {
	for _, u := range us {
		if u.ID == id {
			return u
		}
	}
	return auth.User{ID: id}
}

// member is o's entry e in the leaf item it.
func (h *lib) member(o auth.User, e progress.Entry, it library.Item) FamilyMember {
	m := FamilyMember{UserID: o.ID, Name: o.Name, OwnerName: o.OwnerName, Avatar: o.Avatar, Photo: o.Photo, IsKid: o.IsKid, ItemID: it.ID,
		PositionMs: e.PositionMs, DurationMs: e.DurationMs, Fraction: ratio(e), Finished: e.Finished, Locator: e.Locator,
		UpdatedAt: e.UpdatedAt.UTC().Format(wireTime)}
	switch it.Kind {
	case library.KindEpisode:
		m.Season, m.Episode, m.Title = it.SeasonNo, it.EpisodeNo, it.Title
	case library.KindComicVolume:
		bm := bookMetaOf(it)
		m.Volume, m.Title, m.Pages = bm.Volume, it.Title, bm.Pages
	}
	if n, ok := strings.CutPrefix(e.Locator, "page:"); ok {
		if p, err := strconv.Atoi(n); err == nil && p > 0 {
			m.Page = p
			if m.Pages == 0 && m.Fraction > 0 && m.Fraction < 1 {
				m.Pages = int(float64(p)/m.Fraction + 0.5) // a PDF: the read share is page / pages
			}
		}
	}
	return m
}

// familyOfSet places each profile in a set of leaves (a series' episodes,
// a comic's volumes, in order): at its newest entry when unfinished, else
// at next(...) (Next), else everything is done (Finished, at the newest).
// counted says which leaves Done/Total count (regular episodes).
func (h *lib) familyOfSet(ctx context.Context, fam []auth.User, leaves []library.Item,
	next func(uid int64, finished map[int64]bool, last library.Item) (int64, bool, error), counted func(library.Item) bool) ([]FamilyMember, error) {
	out := []FamilyMember{}
	if len(leaves) == 0 {
		return out, nil
	}
	byID := make(map[int64]library.Item, len(leaves))
	ids := make([]int64, 0, len(leaves))
	total := 0
	for _, l := range leaves {
		byID[l.ID] = l
		ids = append(ids, l.ID)
		if counted(l) {
			total++
		}
	}
	entries, err := h.Progress.Of(ctx, userIDs(fam), ids, true)
	if err != nil {
		return nil, err
	}
	byUser := map[int64][]progress.Entry{} // newest first
	var order []int64
	for _, e := range entries {
		if _, ok := byUser[e.UserID]; !ok {
			order = append(order, e.UserID)
		}
		byUser[e.UserID] = append(byUser[e.UserID], e)
	}
	for _, uid := range order {
		es := byUser[uid]
		o := findUser(fam, uid)
		finished := map[int64]bool{}
		own := map[int64]progress.Entry{}
		done := 0
		for _, e := range es {
			own[e.ItemID] = e
			finished[e.ItemID] = e.Finished
			if e.Finished && counted(byID[e.ItemID]) {
				done++
			}
		}
		last := es[0]
		m := h.member(o, last, byID[last.ItemID])
		if last.Finished {
			id, ok, err := next(uid, finished, byID[last.ItemID])
			if err != nil {
				return nil, err
			}
			if l, in := byID[id]; ok && in {
				e, had := own[id]
				if !had {
					e = progress.Entry{UserID: uid, ItemID: id}
				}
				e.UpdatedAt = last.UpdatedAt
				m = h.member(o, e, l)
				m.Next = e.PositionMs == 0
			}
		}
		m.Done, m.Total = done, total
		out = append(out, m)
	}
	return out, nil
}

// seriesEpisodes are a series' episodes in order (seasons, then episodes).
func (h *lib) seriesEpisodes(ctx context.Context, seriesID int64) ([]library.Item, error) {
	seasons, err := h.Library.Children(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	var out []library.Item
	for _, s := range seasons {
		if s.Kind != library.KindSeason {
			continue
		}
		eps, err := h.Library.Children(ctx, s.ID)
		if err != nil {
			return nil, err
		}
		for _, e := range eps {
			if e.Kind == library.KindEpisode {
				out = append(out, e)
			}
		}
	}
	return out, nil
}

// adoptProgress: POST /api/progress/{itemId}/adopt {"userId": N},
// «Продолжить с места …»: N's unfinished position in the item becomes the
// caller's own (only the caller's row is written); answers the caller's
// new progress like GET /api/progress/{itemId}. 404 when N is not in the
// caller's family view or has no unfinished position there.
func (h *lib) adoptProgress(w http.ResponseWriter, r *http.Request) {
	it, ok := h.itemParam(w, r, "itemId")
	if !ok {
		return
	}
	if !adoptKinds[it.Kind] {
		writeErr(w, r, http.StatusBadRequest, "Прогресс для этого элемента не сохраняется")
		return
	}
	var in struct {
		UserID int64 `json:"userId"`
	}
	if !decode(w, r, &in) {
		return
	}
	ctx, u := r.Context(), userOf(r)
	fam, err := h.family(ctx, u)
	if err != nil {
		internalErr(w, r, "adopt", err)
		return
	}
	hid := auth.HistoryID(ctx) // the caller's own row: the device's history when separate
	if in.UserID == hid || !containsID(userIDs(fam), in.UserID) {
		writeErr(w, r, http.StatusNotFound, "Не найдено")
		return
	}
	done, err := h.Progress.Adopt(ctx, in.UserID, hid, it.ID)
	if err != nil {
		internalErr(w, r, "adopt", err)
		return
	}
	if !done {
		writeErr(w, r, http.StatusNotFound, "Не найдено")
		return
	}
	h.getProgress(w, r)
}

func containsID(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// familyShelfDays: what someone left longer ago is not «Семья смотрит».
const familyShelfDays = 30

// familyShelf is «Семья смотрит»: movies and series other profiles are in
// the middle of (newest first, one card per title), that u may see and is
// not already watching (skip: the titles of u's «Продолжить»). The card's
// progress and subtitle are the newest viewer's: «Мама · С2 Э5». Each card
// comes with when it was last watched.
func (h *lib) familyShelf(ctx context.Context, r *http.Request, u auth.User, skip map[int64]bool) ([]datedCard, error) {
	out := []datedCard{}
	fam, err := h.family(ctx, u)
	if err != nil || len(fam) == 0 {
		return out, err
	}
	since := time.Now().AddDate(0, 0, -familyShelfDays)
	entries, err := h.Progress.StartedBy(ctx, userIDs(fam), []string{library.KindMovie, library.KindEpisode}, since, 10*shelfSize, true)
	if err != nil {
		return nil, err
	}
	// the titles the shelf can show and the episodes watched, read at once
	var ids []int64
	tops := map[int64]bool{}
	for _, e := range entries {
		top := e.ItemID
		if e.SeriesID != 0 {
			top = e.SeriesID
		}
		if skip[top] || tops[top] {
			continue
		}
		if len(tops) >= 2*shelfSize {
			break
		}
		tops[top] = true
		ids = append(ids, top)
		if e.SeriesID != 0 {
			ids = append(ids, e.ItemID)
		}
	}
	ctx = h.withItems(ctx, auth.HistoryID(ctx), ids)
	type title struct {
		card  Card
		at    time.Time
		names []string
	}
	var titles []*title
	byTop := map[int64]*title{}
	for _, e := range entries {
		top := e.ItemID
		if e.SeriesID != 0 {
			top = e.SeriesID
		}
		if skip[top] {
			continue
		}
		name := findUser(fam, e.UserID).Name
		if t := byTop[top]; t != nil {
			if !containsStr(t.names, name) {
				t.names = append(t.names, name)
			}
			continue
		}
		if len(titles) >= shelfSize {
			continue
		}
		it, ok, err := h.visible(ctx, r, top)
		if err != nil {
			return nil, err
		}
		// a title of a folder «Скрыть из общих подборок» is nobody's shelf
		if !ok || it.Unlisted {
			skip[top] = true
			continue
		}
		c := h.card(ctx, auth.HistoryID(ctx), it)
		c.Progress = ratio(e)
		code := ""
		if e.SeriesID != 0 {
			if ep, err := h.itemByID(ctx, e.ItemID); err == nil {
				code = i18n.T(ctx, "С%d, Э%d", ep.SeasonNo, ep.EpisodeNo)
			}
		}
		t := &title{card: c, at: e.UpdatedAt, names: []string{name}}
		t.card.Subtitle = code
		byTop[top] = t
		titles = append(titles, t)
	}
	for _, t := range titles {
		who := strings.Join(t.names, ", ")
		if t.card.Subtitle != "" {
			who += " · " + t.card.Subtitle
		}
		t.card.Subtitle = who
		out = append(out, datedCard{t.at, t.card})
	}
	return out, nil
}

// familyContinue is «Продолжить» of the Family profile f: what f itself is
// in the middle of, and what its members are in the middle of by
// themselves (their own rows only: what f wrote into them is f's, and shows
// once, as f's). One entry a title (a series: its entry of the newest
// watching), newest first, at most limit. The second answer names the
// member of an entry that is a member's, by the entry's item; f's own have
// none. A member that hides its progress (users.hide_progress) is not read.
func (h *lib) familyContinue(ctx context.Context, f auth.User, limit int) ([]progress.Entry, map[int64]auth.User, error) {
	viewers := map[int64]auth.User{}
	own, err := h.Progress.ContinueWatching(ctx, f.ID, limit, false)
	if err != nil || h.Users == nil {
		return own, viewers, err
	}
	ids, err := h.Users.FamilyMembers(ctx, f.ID)
	if err != nil || len(ids) == 0 {
		return own, viewers, err
	}
	all, err := h.Users.ListAll(ctx)
	if err != nil {
		return nil, nil, err
	}
	type pick struct {
		e  progress.Entry
		by *auth.User // nil: f's own
	}
	var order []int64 // the titles, as met
	best := map[int64]pick{}
	take := func(e progress.Entry, by *auth.User) {
		top := e.ItemID
		if e.SeriesID != 0 {
			top = e.SeriesID
		}
		if cur, ok := best[top]; !ok {
			order = append(order, top)
		} else if !e.UpdatedAt.After(cur.e.UpdatedAt) {
			return // a tie keeps the earlier: f's own first
		}
		best[top] = pick{e, by}
	}
	for _, e := range own {
		take(e, nil)
	}
	for _, m := range all {
		if !containsID(ids, m.ID) || m.HideProgress {
			continue
		}
		es, err := h.Progress.ContinueWatching(ctx, m.ID, limit, true)
		if err != nil {
			return nil, nil, err
		}
		for _, e := range es {
			take(e, &m)
		}
	}
	out := make([]progress.Entry, 0, len(order))
	for _, top := range order {
		p := best[top]
		out = append(out, p.e)
		if p.by != nil {
			viewers[p.e.ItemID] = *p.by
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, viewers, nil
}

func containsStr(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// mergeFamilyContinue is the online part of a Family profile's «Продолжить»:
// the Family's own cards (home.continue) and its members' (family.recent,
// each with its viewer). One card a title (its key), the newest; a tie
// keeps the Family's own. fam is newest first.
func mergeFamilyContinue(own []datedCard, fam []familyCard) []datedCard {
	type pick struct {
		d  datedCard
		by *auth.User // nil: the Family's own
	}
	var order []string // the titles, as met
	best := map[string]pick{}
	take := func(d datedCard, by *auth.User) {
		k := d.card.Key
		if cur, ok := best[k]; !ok {
			order = append(order, k)
		} else if !d.at.After(cur.d.at) {
			return
		}
		best[k] = pick{d, by}
	}
	for _, d := range own {
		take(d, nil)
	}
	for i := range fam {
		take(fam[i].datedCard, &fam[i].by)
	}
	out := make([]datedCard, 0, len(order))
	for _, k := range order {
		p := best[k]
		if p.by != nil {
			// a member's place: where in the title they are, not the Family's
			p.d.card.Viewer = &cardViewer{UserID: p.by.ID, Name: p.by.Name, Avatar: p.by.Avatar, Photo: p.by.Photo,
				PositionMs: int64(p.d.card.ResumeSec * 1000)}
		}
		out = append(out, p.d)
	}
	return out
}

// familyOnlineShelf is the online part of «Семья смотрит»: one card a title
// (the newest), «Мама, Папа · С2 Э5», leaving out what skip has (the keys
// of the viewer's own «Продолжить»). fam is newest first.
func familyOnlineShelf(fam []familyCard, skip map[string]bool) []datedCard {
	type title struct {
		d     datedCard
		names []string
	}
	var titles []*title
	byKey := map[string]*title{}
	for _, f := range fam {
		k := f.card.Key
		if skip[k] {
			continue
		}
		if t := byKey[k]; t != nil {
			if !containsStr(t.names, f.by.Name) {
				t.names = append(t.names, f.by.Name)
			}
			continue
		}
		t := &title{d: f.datedCard, names: []string{f.by.Name}}
		byKey[k] = t
		titles = append(titles, t)
	}
	out := make([]datedCard, 0, len(titles))
	for _, t := range titles {
		who := strings.Join(t.names, ", ")
		if t.d.card.Subtitle != "" {
			who += " · " + t.d.card.Subtitle
		}
		t.d.card.Subtitle = who
		out = append(out, t.d)
	}
	return out
}
