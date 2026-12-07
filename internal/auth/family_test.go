package auth

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
)

// famEnv: a Family profile F, a person D (Anna) and a person P.
type famEnv struct {
	t       *testing.T
	s       *Store
	ss      *Sessions
	d       *sql.DB
	admin   User
	f, d1   User // the Family and Anna
	p       User
	nextTag int
}

func newFamEnv(t *testing.T) *famEnv {
	t.Helper()
	ctx := context.Background()
	s, ss, d := newStoresDB(t)
	e := &famEnv{t: t, s: s, ss: ss, d: d}
	var err error
	if e.admin, err = s.CreateFirstAdmin(ctx, "Papa", "secret-pass"); err != nil {
		t.Fatal(err)
	}
	if e.f, err = s.CreateUser(ctx, NewUser{Name: "Семья", Family: true}); err != nil {
		t.Fatal(err)
	}
	if e.d1, err = s.CreateUser(ctx, NewUser{Name: "Anna"}); err != nil {
		t.Fatal(err)
	}
	if e.p, err = s.CreateUser(ctx, NewUser{Name: "Boris"}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *famEnv) family(name string) User {
	e.t.Helper()
	u, err := e.s.CreateUser(context.Background(), NewUser{Name: name, Family: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

func (e *famEnv) exec(q string, args ...any) int64 {
	e.t.Helper()
	res, err := e.d.Exec(q, args...)
	if err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	id, _ := res.LastInsertId()
	return id
}

// item adds a library item; parent 0: none.
func (e *famEnv) item(kind string, parent int64, season, episode int) int64 {
	e.t.Helper()
	e.nextTag++
	var par any
	if parent != 0 {
		par = parent
	}
	return e.exec(`INSERT INTO items(kind, parent_id, title, season_no, episode_no) VALUES(?,?,?,?,?)`,
		kind, par, kind+" "+string(rune('A'+e.nextTag)), season, episode)
}

// row writes a progress row (via: the Family that wrote it, 0: its own).
func (e *famEnv) row(user, item, pos, dur int64, fin int, at string, via int64) {
	e.t.Helper()
	e.exec(`INSERT INTO progress(user_id, item_id, position_ms, duration_ms, finished, updated_at, locator, via_family)
		VALUES(?,?,?,?,?,?, 'loc', ?)`, user, item, pos, dur, fin, at, via)
}

func (e *famEnv) members(f int64) []int64 {
	e.t.Helper()
	m, err := e.s.FamilyMembers(context.Background(), f)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func (e *famEnv) setMember(f, u int64, member bool) error {
	return e.s.SetFamilyMember(context.Background(), f, u, member)
}

func (e *famEnv) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.d.QueryRow(q, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestFamilyProfileIsNeitherAdminNorKid(t *testing.T) {
	ctx := context.Background()
	s, _ := newStores(t)
	if _, err := s.CreateFirstAdmin(ctx, "Papa", "secret-pass"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, NewUser{Name: "Семья", Family: true, IsAdmin: true, Password: "secret-pass-2"}); !errors.Is(err, ErrFamilyRole) {
		t.Fatalf("family admin: %v", err)
	}
	if _, err := s.CreateUser(ctx, NewUser{Name: "Семья", Family: true, IsKid: true}); !errors.Is(err, ErrFamilyRole) {
		t.Fatalf("family kid: %v", err)
	}
	// it is a profile error, not a half-made profile: the name is still free
	u, err := s.CreateUser(ctx, NewUser{Name: "Семья", Family: true})
	if err != nil {
		t.Fatal(err)
	}
	if !u.IsFamily || u.IsAdmin || u.IsKid {
		t.Fatalf("family %+v", u)
	}
	if got, err := s.Get(ctx, u.ID); err != nil || !got.IsFamily {
		t.Fatalf("Get: %+v %v", got, err)
	}
	// it is in the people's list, like any profile
	list, _ := s.List(ctx)
	if i := slices.IndexFunc(list, func(x User) bool { return x.ID == u.ID }); i < 0 || !list[i].IsFamily {
		t.Fatalf("List: %+v", list)
	}
	// and a person's profile is none
	if p, _ := s.CreateUser(ctx, NewUser{Name: "Anna"}); p.IsFamily {
		t.Fatalf("person %+v", p)
	}
}

func TestFamilyMembersExplicit(t *testing.T) {
	ctx := context.Background()
	e := newFamEnv(t)
	got, err := e.s.FamilyMembers(ctx, e.f.ID)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("a new Family has members %#v %v, want an empty list", got, err)
	}
	for range 2 { // adding twice is one member
		if err := e.setMember(e.f.ID, e.d1.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.setMember(e.f.ID, e.p.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := e.members(e.f.ID); !slices.Equal(got, []int64{e.d1.ID, e.p.ID}) {
		t.Fatalf("members %v", got)
	}
	if got, err := e.s.FamiliesOf(ctx, e.d1.ID); err != nil || !slices.Equal(got, []int64{e.f.ID}) {
		t.Fatalf("FamiliesOf %v %v", got, err)
	}
	if got, err := e.s.FamiliesOf(ctx, e.admin.ID); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("FamiliesOf a non-member %#v %v", got, err)
	}
	// removing works, and removing a non-member is not an error
	for range 2 {
		if err := e.setMember(e.f.ID, e.d1.ID, false); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.members(e.f.ID); !slices.Equal(got, []int64{e.p.ID}) {
		t.Fatalf("members after removal %v", got)
	}
	if got, _ := e.s.FamiliesOf(ctx, e.d1.ID); len(got) != 0 {
		t.Fatalf("FamiliesOf after removal %v", got)
	}
	// a member of two Families
	g := e.family("Дача")
	for _, f := range []int64{g.ID, e.f.ID} {
		if err := e.setMember(f, e.p.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := e.s.FamiliesOf(ctx, e.p.ID); !slices.Equal(got, []int64{e.f.ID, g.ID}) {
		t.Fatalf("FamiliesOf of two %v", got)
	}
}

func TestFamilyMemberRules(t *testing.T) {
	ctx := context.Background()
	e := newFamEnv(t)
	g := e.family("Дача")
	kid, _ := e.s.CreateUser(ctx, NewUser{Name: "Kid", IsKid: true})
	svc, _, err := e.s.CreateService(ctx, "machine")
	if err != nil {
		t.Fatal(err)
	}
	managed, err := e.s.CreateManaged(ctx, e.d1.ID, "Гостиная")
	if err != nil {
		t.Fatal(err)
	}

	// familyID must be a Family
	for name, id := range map[string]int64{"person": e.d1.ID, "admin": e.admin.ID, "managed": managed.ID} {
		if err := e.setMember(id, e.p.ID, true); !errors.Is(err, ErrNotFamily) {
			t.Fatalf("%s as a Family: %v", name, err)
		}
		if err := e.setMember(id, e.p.ID, false); !errors.Is(err, ErrNotFamily) {
			t.Fatalf("%s as a Family (removing): %v", name, err)
		}
	}
	// a Family, another Family and a managed account are no members
	for name, id := range map[string]int64{"itself": e.f.ID, "another Family": g.ID, "managed": managed.ID} {
		if err := e.setMember(e.f.ID, id, true); !errors.Is(err, ErrBadMember) {
			t.Fatalf("%s as a member: %v", name, err)
		}
	}
	if got := e.members(e.f.ID); len(got) != 0 {
		t.Fatalf("a refused member was added: %v", got)
	}
	// a kid and a service profile are accepted
	for name, id := range map[string]int64{"kid": kid.ID, "service": svc.ID, "admin": e.admin.ID} {
		if err := e.setMember(e.f.ID, id, true); err != nil {
			t.Fatalf("%s as a member: %v", name, err)
		}
	}
	if got := e.members(e.f.ID); !slices.Equal(got, []int64{e.admin.ID, kid.ID, svc.ID}) {
		t.Fatalf("members %v", got)
	}
	// nobody there
	if err := e.setMember(e.f.ID, 9999, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such member: %v", err)
	}
	if err := e.setMember(9999, e.p.ID, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such Family: %v", err)
	}
}

func TestJoiningFamilySeedsOwnMarks(t *testing.T) {
	e := newFamEnv(t)
	g := e.family("Дача")
	other := e.family("Бабушка")

	movie := e.item("movie", 0, 0, 0)
	done := e.item("movie", 0, 0, 0)
	viaG := e.item("movie", 0, 0, 0)
	series := e.item("series", 0, 0, 0)
	season := e.item("season", series, 1, 0)
	ep1 := e.item("episode", season, 1, 1)
	ep2 := e.item("episode", season, 1, 2)
	comic := e.item("comic", 0, 0, 0)
	vol1 := e.item("comic_volume", comic, 0, 0)
	vol2 := e.item("comic_volume", comic, 0, 0)
	other1 := e.item("movie", 0, 0, 0)

	at := func(s string) string { return "2026-12-0" + s + "T10:00:00.000000000Z" }
	// Anna's own rows before she joins: a movie at 0:43, a finished one, S1E1
	// then S1E2, two comic volumes; one row that a Family wrote
	e.row(e.d1.ID, movie, 43_000, 6_000_000, 0, at("1"), 0)
	e.row(e.d1.ID, done, 5_900_000, 6_000_000, 1, at("1"), 0)
	e.row(e.d1.ID, ep1, 100_000, 1_000_000, 1, at("1"), 0)
	e.row(e.d1.ID, ep2, 120_000, 1_000_000, 0, at("2"), 0)
	e.row(e.d1.ID, vol2, 300_000, 1_000_000, 0, at("3"), 0)
	e.row(e.d1.ID, vol1, 100_000, 1_000_000, 0, at("1"), 0)
	e.row(e.d1.ID, viaG, 77_000, 6_000_000, 0, at("4"), g.ID)
	// someone else's row
	e.row(e.p.ID, other1, 9_000, 6_000_000, 0, at("1"), 0)

	if e.count(`SELECT COUNT(*) FROM progress_own`) != 0 {
		t.Fatal("marks before anyone joined")
	}
	if err := e.setMember(e.f.ID, e.d1.ID, true); err != nil {
		t.Fatal(err)
	}

	type own struct {
		pos, dur int64
		loc      string
		played   int
		at       string
	}
	marks := map[int64]own{}
	rows, err := e.d.Query(`SELECT item_id, position_ms, duration_ms, locator, played, updated_at FROM progress_own WHERE user_id=?`, e.d1.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var item int64
		var o own
		if err := rows.Scan(&item, &o.pos, &o.dur, &o.loc, &o.played, &o.at); err != nil {
			t.Fatal(err)
		}
		marks[item] = o
	}
	rows.Close()
	want := map[int64]own{
		movie: {43_000, 6_000_000, "loc", 0, at("1")},
		done:  {5_900_000, 6_000_000, "loc", 1, at("1")},
		ep1:   {100_000, 1_000_000, "loc", 1, at("1")},
		ep2:   {120_000, 1_000_000, "loc", 0, at("2")},
		vol1:  {100_000, 1_000_000, "loc", 0, at("1")},
		vol2:  {300_000, 1_000_000, "loc", 0, at("3")},
	}
	if len(marks) != len(want) {
		t.Fatalf("marks %+v, want %+v", marks, want)
	}
	for item, w := range want {
		if marks[item] != w {
			t.Errorf("mark of item %d = %+v, want %+v", item, marks[item], w)
		}
	}
	// the series pointer: the last of Anna's own episodes (and volumes)
	last := map[int64]int64{}
	prow, err := e.d.Query(`SELECT series_id, item_id FROM progress_own_last WHERE user_id=?`, e.d1.ID)
	if err != nil {
		t.Fatal(err)
	}
	for prow.Next() {
		var series, item int64
		if err := prow.Scan(&series, &item); err != nil {
			t.Fatal(err)
		}
		last[series] = item
	}
	prow.Close()
	if len(last) != 2 || last[series] != ep2 || last[comic] != vol2 {
		t.Fatalf("pointers %v, want series->ep2 and comic->vol2", last)
	}
	// nobody else's
	if n := e.count(`SELECT COUNT(*) FROM progress_own WHERE user_id<>?`, e.d1.ID); n != 0 {
		t.Fatalf("%d marks of others", n)
	}
	// the rows themselves are as they were
	if n := e.count(`SELECT COUNT(*) FROM progress WHERE user_id=? AND via_family=0`, e.d1.ID); n != 6 {
		t.Fatalf("rows touched: %d own rows", n)
	}

	// joining again, or a second Family, keeps the marks and takes no more
	e.exec(`UPDATE progress_own SET position_ms=44000, updated_at=? WHERE user_id=? AND item_id=?`, at("5"), e.d1.ID, movie)
	for _, f := range []int64{e.f.ID, other.ID} {
		if err := e.setMember(f, e.d1.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count(`SELECT COUNT(*) FROM progress_own WHERE user_id=?`, e.d1.ID); n != 6 {
		t.Fatalf("%d marks after joining again", n)
	}
	if n := e.count(`SELECT position_ms FROM progress_own WHERE user_id=? AND item_id=?`, e.d1.ID, movie); n != 44_000 {
		t.Fatalf("a newer mark was overwritten by the row: %d", n)
	}
	// Boris, who never joined, has none
	if n := e.count(`SELECT COUNT(*) FROM progress_own WHERE user_id=?`, e.p.ID); n != 0 {
		t.Fatalf("a non-member has %d marks", n)
	}
}

func TestFamilyHasNoManagedAccounts(t *testing.T) {
	ctx := context.Background()
	e := newFamEnv(t)
	if _, err := e.s.CreateManaged(ctx, e.f.ID, "Гостиная"); !errors.Is(err, ErrBadOwner) {
		t.Fatalf("CreateManaged: %v", err)
	}
	if _, err := e.s.CreateManagedNamed(ctx, e.f.ID, "Apple TV"); !errors.Is(err, ErrBadOwner) {
		t.Fatalf("CreateManagedNamed: %v", err)
	}
	// «Отдельная история» of a device signed in as the Family
	tok, err := e.ss.CreateBrowser(ctx, e.f.ID, "Safari", "macOS")
	if err != nil {
		t.Fatal(err)
	}
	_, sess, err := e.ss.LookupSession(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.ss.SwitchOn(ctx, sess, 0, "Гостиная"); !errors.Is(err, ErrBadOwner) {
		t.Fatalf("SwitchOn: %v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM users WHERE owner_id IS NOT NULL`); n != 0 {
		t.Fatalf("%d managed accounts were made", n)
	}
	// a person still can
	if _, err := e.s.CreateManaged(ctx, e.d1.ID, "Гостиная"); err != nil {
		t.Fatal(err)
	}
}

func TestFamilyDeleteReleasesRows(t *testing.T) {
	ctx := context.Background()
	e := newFamEnv(t)
	g := e.family("Дача")
	for _, m := range []int64{e.d1.ID, e.p.ID} {
		if err := e.setMember(e.f.ID, m, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.setMember(g.ID, e.d1.ID, true); err != nil {
		t.Fatal(err)
	}
	movie := e.item("movie", 0, 0, 0)
	both := e.item("movie", 0, 0, 0)
	own := e.item("movie", 0, 0, 0)
	viaG := e.item("movie", 0, 0, 0)
	at := func(s string) string { return "2026-12-0" + s + "T10:00:00.000000000Z" }

	// the Family watched `movie` and `both`; Anna had been at 0:43 of `movie`
	// herself (her own mark), Boris had not seen either
	e.row(e.d1.ID, movie, 65_000, 6_000_000, 0, at("5"), e.f.ID)
	e.row(e.p.ID, movie, 65_000, 6_000_000, 0, at("5"), e.f.ID)
	e.row(e.d1.ID, both, 90_000, 6_000_000, 1, at("5"), e.f.ID)
	e.exec(`INSERT INTO progress_own(user_id, item_id, position_ms, duration_ms, locator, played, updated_at) VALUES(?,?,?,?,?,?,?)`,
		e.d1.ID, movie, 43_000, 6_000_000, "mine", 0, at("2"))
	e.exec(`INSERT INTO progress_own(user_id, item_id, position_ms, duration_ms, locator, played, updated_at) VALUES(?,?,?,?,?,?,?)`,
		e.d1.ID, both, 5_000_000, 6_000_000, "mine", 1, at("3"))
	// Anna's own row, and one that the other Family wrote
	e.row(e.d1.ID, own, 10_000, 6_000_000, 0, at("1"), 0)
	e.row(e.d1.ID, viaG, 20_000, 6_000_000, 0, at("4"), g.ID)
	e.exec(`INSERT INTO progress_own(user_id, item_id, position_ms, duration_ms, locator, played, updated_at) VALUES(?,?,?,?,?,?,?)`,
		e.d1.ID, viaG, 15_000, 6_000_000, "mine", 0, at("2"))

	if err := e.s.Delete(ctx, e.f.ID); err != nil {
		t.Fatal(err)
	}

	type row struct {
		pos, fin int64
		via      int64
		loc, at  string
	}
	get := func(user, item int64) (row, bool) {
		var r row
		err := e.d.QueryRow(`SELECT position_ms, finished, via_family, locator, updated_at FROM progress WHERE user_id=? AND item_id=?`, user, item).
			Scan(&r.pos, &r.fin, &r.via, &r.loc, &r.at)
		if errors.Is(err, sql.ErrNoRows) {
			return r, false
		}
		if err != nil {
			t.Fatal(err)
		}
		return r, true
	}
	// Anna's row is her own mark again; the mark is spent
	if r, ok := get(e.d1.ID, movie); !ok || r != (row{43_000, 0, 0, "mine", at("2")}) {
		t.Fatalf("Anna's movie %+v %v", r, ok)
	}
	if r, ok := get(e.d1.ID, both); !ok || r != (row{5_000_000, 1, 0, "mine", at("3")}) {
		t.Fatalf("Anna's second movie %+v %v", r, ok)
	}
	if n := e.count(`SELECT COUNT(*) FROM progress_own WHERE user_id=? AND item_id IN (?,?)`, e.d1.ID, movie, both); n != 0 {
		t.Fatalf("%d marks of released rows left", n)
	}
	// Boris had no mark: the row is his now
	if r, ok := get(e.p.ID, movie); !ok || r != (row{65_000, 0, 0, "loc", at("5")}) {
		t.Fatalf("Boris's movie %+v %v", r, ok)
	}
	// what was never the Family's is as it was
	if r, ok := get(e.d1.ID, own); !ok || r.via != 0 || r.pos != 10_000 {
		t.Fatalf("own row %+v %v", r, ok)
	}
	if r, ok := get(e.d1.ID, viaG); !ok || r.via != g.ID || r.pos != 20_000 {
		t.Fatalf("the other Family's row %+v %v", r, ok)
	}
	if n := e.count(`SELECT COUNT(*) FROM progress_own WHERE user_id=? AND item_id=?`, e.d1.ID, viaG); n != 1 {
		t.Fatalf("the other Family's mark: %d", n)
	}
	// the membership goes with the profile, the other Family's stays
	if n := e.count(`SELECT COUNT(*) FROM family_members WHERE family_id=? OR user_id=?`, e.f.ID, e.f.ID); n != 0 {
		t.Fatalf("%d family_members rows of the deleted Family", n)
	}
	if got, _ := e.s.FamiliesOf(ctx, e.d1.ID); !slices.Equal(got, []int64{g.ID}) {
		t.Fatalf("FamiliesOf %v", got)
	}
	if n := e.count(`SELECT COUNT(*) FROM progress WHERE via_family=?`, e.f.ID); n != 0 {
		t.Fatalf("%d rows still name the deleted Family", n)
	}
}

func TestFamilyDeleteDropsStalePointers(t *testing.T) {
	ctx := context.Background()
	e := newFamEnv(t)
	g := e.family("Дача")
	for _, f := range []int64{e.f.ID, g.ID} {
		if err := e.setMember(f, e.d1.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	at := func(s string) string { return "2026-12-0" + s + "T10:00:00.000000000Z" }
	// series: the Family wrote E2 after Anna's own E1; other: only the other
	// Family wrote; both: both did; untouched: no Family did; comic: volumes
	type show struct{ series, first, second, third int64 }
	mk := func() show {
		s := e.item("series", 0, 0, 0)
		se := e.item("season", s, 1, 0)
		return show{s, e.item("episode", se, 1, 1), e.item("episode", se, 1, 2), e.item("episode", se, 1, 3)}
	}
	series, other, both, untouched := mk(), mk(), mk(), mk()
	comic := e.item("comic", 0, 0, 0)
	vol1, vol2 := e.item("comic_volume", comic, 0, 0), e.item("comic_volume", comic, 0, 0)
	pointer := func(s, item int64) {
		e.row(e.d1.ID, item, 43_000, 100_000, 0, at("1"), 0)
		e.exec(`INSERT INTO progress_own_last(user_id, series_id, item_id, updated_at) VALUES(?,?,?,?)`, e.d1.ID, s, item, at("1"))
	}
	for _, sh := range []show{series, other, both, untouched} {
		pointer(sh.series, sh.first)
	}
	pointer(comic, vol1)
	e.row(e.d1.ID, series.second, 90_000, 100_000, 0, at("2"), e.f.ID)
	e.row(e.d1.ID, other.second, 90_000, 100_000, 0, at("2"), g.ID)
	e.row(e.d1.ID, both.second, 90_000, 100_000, 0, at("2"), e.f.ID)
	e.row(e.d1.ID, both.third, 90_000, 100_000, 0, at("3"), g.ID)
	e.row(e.d1.ID, vol2, 90_000, 100_000, 0, at("2"), e.f.ID)
	if err := e.s.Delete(ctx, e.f.ID); err != nil {
		t.Fatal(err)
	}
	has := func(s int64) bool {
		return e.count(`SELECT COUNT(*) FROM progress_own_last WHERE user_id=? AND series_id=?`, e.d1.ID, s) == 1
	}
	if has(series.series) || has(comic) {
		t.Fatal("pointers of series the deleted Family wrote into are left")
	}
	if !has(other.series) || !has(both.series) || !has(untouched.series) {
		t.Fatal("a pointer the deleted Family had nothing to do with is gone")
	}
}

// A Family's «unwatched» takes its rows away and leaves the members' own
// marks, to be restored (a mark with no row). With the Family deleted
// nothing is left to restore them from, and the member keeps its place: each
// such mark becomes the member's own row (position, «watched» and time as
// the mark had them) and goes; the series pointers to them go too. Not for a
// member of another Family as well (it may be that one's doing). A mark of
// a row that exists and a pointer of a series no Family touched stay.
func TestFamilyDeleteWritesBackMarksWithNoRow(t *testing.T) {
	ctx := context.Background()
	e := newFamEnv(t)
	g := e.family("Дача")
	for _, m := range []int64{e.d1.ID, e.p.ID} {
		if err := e.setMember(e.f.ID, m, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.setMember(g.ID, e.p.ID, true); err != nil {
		t.Fatal(err)
	}
	at := func(s string) string { return "2026-12-0" + s + "T10:00:00.000000000Z" }
	mark := func(user, item int64, pos int64, played int) {
		e.exec(`INSERT INTO progress_own(user_id, item_id, position_ms, duration_ms, locator, played, updated_at) VALUES(?,?,?,?,?,?,?)`,
			user, item, pos, 6_000_000, "mine", played, at("2"))
	}
	pointer := func(user, series, item int64) {
		e.exec(`INSERT INTO progress_own_last(user_id, series_id, item_id, updated_at) VALUES(?,?,?,?)`, user, series, item, at("2"))
	}
	show := func() (series, first, second int64) {
		series = e.item("series", 0, 0, 0)
		season := e.item("season", series, 1, 0)
		return series, e.item("episode", season, 1, 1), e.item("episode", season, 1, 2)
	}
	movie := e.item("movie", 0, 0, 0)
	finished := e.item("movie", 0, 0, 0)
	series, first, _ := show()
	// the Family's «unwatched» took Anna's rows of the movies and of the episode: her marks and the pointer are all that is left
	mark(e.d1.ID, movie, 43_000, 0)
	mark(e.d1.ID, finished, 5_900_000, 1)
	mark(e.d1.ID, first, 43_000, 0)
	pointer(e.d1.ID, series, first)
	// Boris is in another Family too: the same, but not necessarily the deleted one's doing
	mark(e.p.ID, movie, 43_000, 0)
	mark(e.p.ID, first, 43_000, 0)
	pointer(e.p.ID, series, first)
	// what has a row stays: Anna's mark of a movie she has her own row of, a series nobody touched
	owned := e.item("movie", 0, 0, 0)
	e.row(e.d1.ID, owned, 50_000, 6_000_000, 0, at("3"), 0)
	mark(e.d1.ID, owned, 43_000, 0)
	quiet, quietFirst, _ := show()
	e.row(e.d1.ID, quietFirst, 43_000, 6_000_000, 0, at("2"), 0)
	pointer(e.d1.ID, quiet, quietFirst)

	if err := e.s.Delete(ctx, e.f.ID); err != nil {
		t.Fatal(err)
	}
	marks := func(user, item int64) int {
		return e.count(`SELECT COUNT(*) FROM progress_own WHERE user_id=? AND item_id=?`, user, item)
	}
	pointers := func(user, series int64) int {
		return e.count(`SELECT COUNT(*) FROM progress_own_last WHERE user_id=? AND series_id=?`, user, series)
	}
	rowOf := func(user, item int64) (pos, fin, via int64, loc, at string, n int) {
		err := e.d.QueryRow(`SELECT position_ms, finished, via_family, locator, updated_at FROM progress WHERE user_id=? AND item_id=?`, user, item).
			Scan(&pos, &fin, &via, &loc, &at)
		if err == nil {
			n = 1
		} else if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return
	}
	// Anna: her own rows, as the marks had them; the marks and the pointer are gone
	for item, want := range map[int64][2]int64{movie: {43_000, 0}, finished: {5_900_000, 1}, first: {43_000, 0}} {
		pos, fin, via, loc, when, n := rowOf(e.d1.ID, item)
		if n != 1 || pos != want[0] || fin != want[1] || via != 0 || loc != "mine" || when != at("2") {
			t.Fatalf("Anna's row of %d: %d %d %d %q %q (%d)", item, pos, fin, via, loc, when, n)
		}
		if marks(e.d1.ID, item) != 0 {
			t.Fatalf("Anna's mark of %d is left", item)
		}
	}
	if pointers(e.d1.ID, series) != 0 {
		t.Fatal("Anna's pointer to the marks is left")
	}
	// Boris is in another Family: marks and pointer stay, and no row is made of them
	if marks(e.p.ID, movie) != 1 || marks(e.p.ID, first) != 1 || pointers(e.p.ID, series) != 1 {
		t.Fatal("Boris is in another Family: his marks and pointer stay")
	}
	if _, _, _, _, _, n := rowOf(e.p.ID, movie); n != 0 {
		t.Fatal("a row was written for Boris")
	}
	if marks(e.d1.ID, owned) != 1 || pointers(e.d1.ID, quiet) != 1 {
		t.Fatal("a mark of an existing row, or a pointer of a series the Family never touched, is gone")
	}
	if pos, _, _, _, _, _ := rowOf(e.d1.ID, owned); pos != 50_000 {
		t.Fatalf("Anna's existing row changed: %d", pos)
	}
}

func TestUserPatchCannotTurnFamilyIntoAdmin(t *testing.T) {
	ctx := context.Background()
	e := newFamEnv(t)
	yes := true
	if err := e.s.Update(ctx, e.f.ID, UserPatch{IsAdmin: &yes}); !errors.Is(err, ErrFamilyRole) {
		t.Fatalf("admin: %v", err)
	}
	if err := e.s.Update(ctx, e.f.ID, UserPatch{IsKid: &yes}); !errors.Is(err, ErrFamilyRole) {
		t.Fatalf("kid: %v", err)
	}
	pw := "abcdef-ghijk"
	if err := e.s.Update(ctx, e.f.ID, UserPatch{IsAdmin: &yes, Password: &pw}); !errors.Is(err, ErrFamilyRole) {
		t.Fatalf("admin with a password: %v", err)
	}
	got, _ := e.s.Get(ctx, e.f.ID)
	if got.IsAdmin || got.IsKid || !got.IsFamily {
		t.Fatalf("after refused patches %+v", got)
	}
	// an ordinary change still works, and a Family stays one
	name, avatar := "Все мы", "grad-3"
	if err := e.s.Update(ctx, e.f.ID, UserPatch{Name: &name, Avatar: &avatar}); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.Get(ctx, e.f.ID); got.Name != name || !got.IsFamily {
		t.Fatalf("after rename %+v", got)
	}
}

func TestFamilyHintFlag(t *testing.T) {
	ctx := context.Background()
	e := newFamEnv(t)
	for _, u := range []User{e.admin, e.f, e.d1, e.p} {
		if seen, err := e.s.FamilyHintSeen(ctx, u.ID); err != nil || seen {
			t.Fatalf("new profile %q: seen=%v err=%v", u.Name, seen, err)
		}
	}
	if err := e.s.MarkFamilyHintSeen(ctx, e.d1.ID); err != nil {
		t.Fatal(err)
	}
	if seen, err := e.s.FamilyHintSeen(ctx, e.d1.ID); err != nil || !seen {
		t.Fatalf("after mark: seen=%v err=%v", seen, err)
	}
	// marking again changes nothing and is no error
	if err := e.s.MarkFamilyHintSeen(ctx, e.d1.ID); err != nil {
		t.Fatalf("second mark: %v", err)
	}
	if seen, _ := e.s.FamilyHintSeen(ctx, e.d1.ID); !seen {
		t.Fatal("second mark cleared the flag")
	}
	// the flag is per profile
	if seen, _ := e.s.FamilyHintSeen(ctx, e.p.ID); seen {
		t.Fatal("another profile's flag was set")
	}
	// a profile that is not there
	if _, err := e.s.FamilyHintSeen(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown profile: %v", err)
	}
	if err := e.s.MarkFamilyHintSeen(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mark unknown profile: %v", err)
	}
}

func TestAnyFamily(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newStoresDB(t)
	if _, err := s.CreateFirstAdmin(ctx, "Papa", "secret-pass"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, NewUser{Name: "Anna"}); err != nil {
		t.Fatal(err)
	}
	if has, err := s.AnyFamily(ctx); err != nil || has {
		t.Fatalf("no Family: %v %v", has, err)
	}
	f, err := s.CreateUser(ctx, NewUser{Name: "Семья", Family: true})
	if err != nil {
		t.Fatal(err)
	}
	if has, err := s.AnyFamily(ctx); err != nil || !has {
		t.Fatalf("one Family: %v %v", has, err)
	}
	if err := s.Delete(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if has, err := s.AnyFamily(ctx); err != nil || has {
		t.Fatalf("Family deleted: %v %v", has, err)
	}
}

func TestIsFamilyMember(t *testing.T) {
	ctx := context.Background()
	e := newFamEnv(t)
	other := e.family("Дача")
	if err := e.s.SetFamilyMember(ctx, e.f.ID, e.d1.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		family, user int64
		want         bool
		what         string
	}{
		{e.f.ID, e.d1.ID, true, "member"},
		{e.f.ID, e.p.ID, false, "not a member"},
		{other.ID, e.d1.ID, false, "member of another Family only"},
		{e.p.ID, e.d1.ID, false, "a person is no Family"},
		{9999, e.d1.ID, false, "no such Family"},
	} {
		if got, err := e.s.IsFamilyMember(ctx, c.family, c.user); err != nil || got != c.want {
			t.Errorf("%s: got %v err %v, want %v", c.what, got, err, c.want)
		}
	}
	if err := e.s.SetFamilyMember(ctx, e.f.ID, e.d1.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.IsFamilyMember(ctx, e.f.ID, e.d1.ID); got {
		t.Error("still a member after removal")
	}
}
