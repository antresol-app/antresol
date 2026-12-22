package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db/dbtest"
)

// newPairEnv is newEnv with the database (pairing needs it) and a fixed
// server id.
func newPairEnv(t *testing.T) (*env, *http.Cookie) {
	t.Helper()
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	st, ss := auth.NewStore(d), auth.NewSessions(d)
	e := &env{db: d, t: t, store: st, h: NewRouter(Deps{Users: st, Sessions: ss, DB: d, ServerID: "srv0123"})}
	return e, e.setup()
}

const tvStart = `{"device":{"id":"tv-livingroom-1","name":"Гостиная","model":"Android TV","version":"3.1"}}`

type pairStartOut struct {
	Code, Secret, ExpiresAt, URL, ServerID string
	Interval                               int
}

func (e *env) pairStart(body string) pairStartOut {
	e.t.Helper()
	w := e.do("POST", "/api/auth/pair/start", body, nil)
	if w.Code != 200 {
		e.t.Fatalf("start %d %s", w.Code, w.Body)
	}
	var out pairStartOut
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) pairPoll(secret string) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(map[string]string{"secret": secret})
	w := e.do("POST", "/api/auth/pair/poll", string(b), nil)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func codeBody(code string, userID int64) string {
	b, _ := json.Marshal(map[string]any{"code": code, "userId": userID})
	return string(b)
}

func TestPairFlowIssuesDeviceToken(t *testing.T) {
	t.Parallel()
	e, admin := newPairEnv(t)
	st := e.pairStart(tvStart)
	if st.Interval != pairPollInterval || st.ServerID != "srv0123" || st.ExpiresAt == "" ||
		st.URL != "http://example.com/pair?code="+st.Code+"&sid=srv0123" {
		t.Fatalf("start %+v", st)
	}
	if code, out := e.pairPoll(st.Secret); code != 200 || out["status"] != "pending" {
		t.Fatalf("pending %d %v", code, out)
	}
	w := e.do("POST", "/api/auth/pair/lookup", codeBody(st.Code, 0), admin)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"Гостиная"`) || !strings.Contains(w.Body.String(), `"remote":false`) {
		t.Fatalf("lookup %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), st.Secret) {
		t.Fatal("lookup leaks the secret")
	}
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, 0), admin); w.Code != 200 {
		t.Fatalf("approve %d %s", w.Code, w.Body)
	}
	code, out := e.pairPoll(st.Secret)
	tok, _ := out["token"].(string)
	user, _ := out["user"].(map[string]any)
	if code != 200 || out["status"] != "approved" || tok == "" || user["name"] != "Папа" {
		t.Fatalf("approved %d %v", code, out)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(tok)...); w.Code != 200 {
		t.Fatalf("token %d %s", w.Code, w.Body)
	}
	// the TV shows up in «Устройства» like any signed-in app
	if w := e.do("GET", "/api/me/devices", "", admin); !strings.Contains(w.Body.String(), `"name":"Гостиная","model":"Android TV"`) {
		t.Fatalf("devices %s", w.Body)
	}
	if code, out := e.pairPoll(st.Secret); code != 410 || out["status"] != "expired" {
		t.Fatalf("second pickup %d %v", code, out)
	}
}

func TestPairNeedsSession(t *testing.T) {
	t.Parallel()
	e, _ := newPairEnv(t)
	st := e.pairStart(tvStart)
	for _, p := range []string{"/api/auth/pair/lookup", "/api/auth/pair/approve", "/api/auth/pair/deny"} {
		if w := e.do("POST", p, codeBody(st.Code, 0), nil); w.Code != 401 {
			t.Fatalf("%s without a session: %d", p, w.Code)
		}
	}
}

func TestPairDeny(t *testing.T) {
	t.Parallel()
	e, admin := newPairEnv(t)
	st := e.pairStart(tvStart)
	if w := e.do("POST", "/api/auth/pair/deny", codeBody(st.Code, 0), admin); w.Code != 204 {
		t.Fatalf("deny %d %s", w.Code, w.Body)
	}
	if code, out := e.pairPoll(st.Secret); code != 410 || out["status"] != "denied" || out["error"] == "" {
		t.Fatalf("poll %d %v", code, out)
	}
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, 0), admin); w.Code != 404 {
		t.Fatalf("approve after deny %d", w.Code)
	}
}

func TestPairWhoMayApproveForWhom(t *testing.T) {
	t.Parallel()
	e, admin := newPairEnv(t)
	mama := e.addUser(`{"name":"Мама","password":"mama1"}`, admin)
	kid := e.addUser(`{"name":"Маша","password":"masha","isKid":true}`, admin)
	login := func(id int64, pw string) *http.Cookie {
		b, _ := json.Marshal(map[string]any{"userId": id, "password": pw})
		c := session(e.do("POST", "/api/login", string(b), nil))
		if c == nil {
			t.Fatalf("login %d", id)
		}
		return c
	}
	mamaC, kidC := login(mama.ID, "mama1"), login(kid.ID, "masha")
	st := e.pairStart(tvStart)
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, kid.ID), mamaC); w.Code != 403 {
		t.Fatalf("adult for another profile %d", w.Code)
	}
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, mama.ID), kidC); w.Code != 403 {
		t.Fatalf("kid for another profile %d", w.Code)
	}
	// an admin sets up the kid's TV
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, kid.ID), admin); w.Code != 200 {
		t.Fatalf("admin for the kid %d %s", w.Code, w.Body)
	}
	_, out := e.pairPoll(st.Secret)
	if user, _ := out["user"].(map[string]any); user["isKid"] != true {
		t.Fatalf("%v", out)
	}
	// a kid signs a TV in to itself
	st2 := e.pairStart(`{"device":{"id":"tv-kidsroom-01","name":"Детская"}}`)
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st2.Code, 0), kidC); w.Code != 200 {
		t.Fatalf("kid for itself %d %s", w.Code, w.Body)
	}
}

func TestPairRemoteTVPasswordlessRefused(t *testing.T) {
	t.Parallel()
	e, admin := newPairEnv(t)
	kid := e.addUser(`{"name":"Маша"}`, admin) // no password
	e.peer = "8.8.8.8:4000"
	st := e.pairStart(tvStart)
	e.peer = ""
	w := e.do("POST", "/api/auth/pair/lookup", codeBody(st.Code, 0), admin)
	if !strings.Contains(w.Body.String(), `"remote":true`) {
		t.Fatalf("lookup %s", w.Body)
	}
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, kid.ID), admin); w.Code != 403 || w.Header().Get("X-Vault-Error") != "remote-passwordless" {
		t.Fatalf("passwordless for a remote TV %d %s", w.Code, w.Body)
	}
	// with a password it is fine
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, 0), admin); w.Code != 200 {
		t.Fatalf("admin %d %s", w.Code, w.Body)
	}
}

func TestPairCodeGuessesThrottled(t *testing.T) {
	t.Parallel()
	e, admin := newPairEnv(t)
	for i := range 5 {
		if w := e.do("POST", "/api/auth/pair/lookup", codeBody("AAAAAA", 0), admin); w.Code != 404 {
			t.Fatalf("guess %d: %d", i, w.Code)
		}
	}
	st := e.pairStart(tvStart)
	w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, 0), admin)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("after 5 bad codes: %d", w.Code)
	}
}

func TestPairPollUnknownSecretThrottled(t *testing.T) {
	t.Parallel()
	e, _ := newPairEnv(t)
	for range 5 {
		if code, out := e.pairPoll("not-a-secret"); code != 410 || out["status"] != "expired" {
			t.Fatalf("%d %v", code, out)
		}
	}
	if code, _ := e.pairPoll("not-a-secret"); code != 429 {
		t.Fatalf("after 5 unknown secrets %d", code)
	}
}

func TestPairStartChecks(t *testing.T) {
	t.Parallel()
	e, _ := newPairEnv(t)
	if w := e.do("POST", "/api/auth/pair/start", `{"device":{"id":"x"}}`, nil); w.Code != 400 {
		t.Fatalf("short device id %d", w.Code)
	}
	for i := range auth.PairingMaxPerClient {
		e.pairStart(`{"device":{"id":"tv-device-0` + string(rune('a'+i)) + `"}}`)
	}
	w := e.do("POST", "/api/auth/pair/start", `{"device":{"id":"tv-device-0z"}}`, nil)
	if w.Code != 429 || w.Header().Get("Retry-After") != "30" {
		t.Fatalf("over the cap %d %v", w.Code, w.Header())
	}
}

// A managed account has no sign-in: an administrator cannot approve a QR
// sign-in for one, whatever the request names.
func TestPairApproveRefusesAManagedAccount(t *testing.T) {
	t.Parallel()
	e, admin := newPairEnv(t)
	acc, err := e.store.CreateManaged(context.Background(), 1, "Гостиная")
	if err != nil {
		t.Fatal(err)
	}
	st := e.pairStart(tvStart)
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, acc.ID), admin); w.Code != 404 {
		t.Fatalf("approve for a managed account: %d %s", w.Code, w.Body)
	}
	// nothing was decided: the request is still open and signs nobody in
	if code, out := e.pairPoll(st.Secret); code != 200 || out["status"] != "pending" || out["token"] != nil {
		t.Fatalf("poll %d %v", code, out)
	}
	var n int
	e.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id=?`, acc.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d sessions of a managed account", n)
	}
}

// pairLookup is the part of the lookup answer that tells the phone what to
// offer.
type pairLookup struct {
	Remote bool
	Target *struct {
		ID                           int64
		Name, Avatar                 string
		IsFamily, IsKid, HasPassword bool
	}
	Choices []pairLookupChoice
	// Selected is the id of the choice offered first.
	Selected int64
	Hint     string
}

type pairLookupChoice struct {
	ID              int64
	Name, Kind      string
	IsKid, Disabled bool
	Members         []string
	Reason, Note    string
}

func (e *env) pairLookup(code string, c *http.Cookie, hdr ...string) pairLookup {
	e.t.Helper()
	w := e.do("POST", "/api/auth/pair/lookup", codeBody(code, 0), c, hdr...)
	if w.Code != 200 {
		e.t.Fatalf("lookup %d %s", w.Code, w.Body)
	}
	var out pairLookup
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// startFor starts a TV's request bound to the profile (0: not bound) from
// the device id.
func (e *env) startFor(device string, userID int64) pairStartOut {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"device": map[string]string{"id": device, "name": "Гостиная"}, "userId": userID})
	return e.pairStart(string(b))
}

// pending asserts that the TV's request is still open and signed nobody in.
func (e *env) pending(secret string) {
	e.t.Helper()
	if code, out := e.pairPoll(secret); code != 200 || out["status"] != "pending" || out["token"] != nil {
		e.t.Fatalf("poll %d %v", code, out)
	}
}

func (e *env) approvedAs(secret string) map[string]any {
	e.t.Helper()
	code, out := e.pairPoll(secret)
	if code != 200 || out["status"] != "approved" || out["token"] == "" {
		e.t.Fatalf("poll %d %v", code, out)
	}
	user, _ := out["user"].(map[string]any)
	return user
}

func choiceIDs(cs []pairLookupChoice) []int64 {
	ids := []int64{}
	for _, c := range cs {
		ids = append(ids, c.ID)
	}
	return ids
}

func TestPairLookupChoices(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	st := e.pairStart(tvStart)

	// Daria: herself, then the Families she belongs to
	d := e.pairLookup(st.Code, w.dc)
	if !slices.Equal(choiceIDs(d.Choices), []int64{w.d.ID, w.f.ID, w.g.ID}) || d.Selected != w.f.ID {
		t.Fatalf("Daria: %+v", d)
	}
	if c := d.Choices[0]; c.Kind != "self" || c.Name != "Daria" || c.Disabled || c.Reason != "" || c.Note != "" {
		t.Fatalf("self: %+v", c)
	}
	if c := d.Choices[1]; c.Kind != "family" || c.Name != "Семья" || c.Disabled || c.IsKid || !slices.Equal(c.Members, []string{"Daria", "Павел", "Маша"}) {
		t.Fatalf("Family: %+v", c)
	}
	if c := d.Choices[2]; c.Kind != "family" || c.Disabled || !slices.Equal(c.Members, []string{"Daria", "Павел"}) {
		t.Fatalf("Family without a password: %+v", c)
	}
	if d.Target != nil {
		t.Fatalf("a target on an unbound request: %+v", d.Target)
	}

	// Павел has no password: the Family with one is offered, but not open to him
	p := e.pairLookup(st.Code, w.pc)
	if !slices.Equal(choiceIDs(p.Choices), []int64{w.p.ID, w.f.ID, w.g.ID}) || p.Selected != w.g.ID {
		t.Fatalf("Павел: %+v", p)
	}
	if c := p.Choices[1]; !c.Disabled || c.Reason != "family-password" || c.Note == "" {
		t.Fatalf("Павел, the Family with a password: %+v", c)
	}
	if c := p.Choices[2]; c.Disabled || c.Reason != "" {
		t.Fatalf("Павел, the Family without: %+v", c)
	}
	if en := e.pairLookup(st.Code, w.pc, "Accept-Language", "en"); en.Choices[1].Note !=
		"“Семья” has a password. Set a password for your profile to open the Family from a phone" {
		t.Fatalf("note in English: %q", en.Choices[1].Note)
	}

	// a kid is offered itself, even though it belongs to a Family
	k := e.pairLookup(st.Code, w.kc)
	if len(k.Choices) != 1 || k.Choices[0].ID != w.k.ID || k.Choices[0].Kind != "self" || k.Choices[0].IsKid != true || k.Selected != w.k.ID {
		t.Fatalf("kid: %+v", k)
	}

	// a stranger: only herself
	if x := e.pairLookup(st.Code, w.xc); len(x.Choices) != 1 || x.Choices[0].Kind != "self" || x.Selected != w.x.ID {
		t.Fatalf("stranger: %+v", x)
	}

	// the administrator: herself, then every other profile, Families marked
	a := e.pairLookup(st.Code, w.ac)
	if a.Selected != w.a.ID || a.Choices[0].ID != w.a.ID || a.Choices[0].Kind != "self" {
		t.Fatalf("admin: %+v", a)
	}
	kinds := map[int64]string{}
	for _, c := range a.Choices {
		kinds[c.ID] = c.Kind
		if c.Disabled {
			t.Fatalf("the administrator may pick %+v", c)
		}
	}
	want := map[int64]string{w.a.ID: "self", w.d.ID: "profile", w.p.ID: "profile", w.k.ID: "profile", w.x.ID: "profile",
		w.a0.ID: "profile", w.f.ID: "family", w.g.ID: "family"}
	if len(a.Choices) != len(want) || !maps.Equal(kinds, want) {
		t.Fatalf("admin's choices %v, want %v", kinds, want)
	}
	for _, c := range a.Choices {
		if c.ID == w.k.ID && !c.IsKid {
			t.Fatalf("the kid's choice is not marked: %+v", c)
		}
	}

	// a request bound to the Family: one choice, the Family, whoever looks
	b := e.startFor("tv-signin-02", w.f.ID)
	if bd := e.pairLookup(b.Code, w.dc); len(bd.Choices) != 1 || bd.Choices[0].ID != w.f.ID || bd.Choices[0].Disabled || bd.Selected != w.f.ID {
		t.Fatalf("bound, Daria: %+v", bd)
	}
	if bk := e.pairLookup(b.Code, w.kc); len(bk.Choices) != 1 || !bk.Choices[0].Disabled || bk.Choices[0].Reason != "kid" || bk.Choices[0].Note == "" || bk.Selected != w.f.ID {
		t.Fatalf("bound, the kid: %+v", bk)
	}
	if bx := e.pairLookup(b.Code, w.xc); bx.Choices[0].Reason != "not-allowed" || !bx.Choices[0].Disabled {
		t.Fatalf("bound, a stranger: %+v", bx)
	}
	if bp := e.pairLookup(b.Code, w.pc); bp.Choices[0].Reason != "family-password" {
		t.Fatalf("bound, Павел: %+v", bp)
	}
}

func TestPairLookupHint(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	e := w.e
	st := e.pairStart(tvStart)
	hint := func(c *http.Cookie) string { return e.pairLookup(st.Code, c).Hint }

	// no Family yet: an administrator is told to create one, an adult to ask
	if h := hint(w.ac); h != "create" {
		t.Fatalf("admin %q", h)
	}
	if h := hint(w.dc); h != "ask-admin" {
		t.Fatalf("adult %q", h)
	}
	if h := hint(w.kc); h != "" {
		t.Fatalf("kid %q", h)
	}
	// looking is not seeing: the hint stays until the app says it showed it
	if h := hint(w.dc); h != "ask-admin" {
		t.Fatalf("adult, the second lookup %q", h)
	}
	// a switch on the TV (a bound request) never carries it
	b := e.startFor("tv-signin-02", w.d.ID)
	if h := e.pairLookup(b.Code, w.dc).Hint; h != "" {
		t.Fatalf("bound request %q", h)
	}
	if h := e.pairLookup(b.Code, w.ac).Hint; h != "" {
		t.Fatalf("bound request, admin %q", h)
	}

	// shown once, per profile
	if rec := e.do("POST", "/api/auth/pair/hint-seen", "", nil); rec.Code != 401 {
		t.Fatalf("hint-seen without a session %d", rec.Code)
	}
	for range 2 { // twice is no error
		if rec := e.do("POST", "/api/auth/pair/hint-seen", "", w.dc); rec.Code != 204 {
			t.Fatalf("hint-seen %d %s", rec.Code, rec.Body)
		}
	}
	if h := hint(w.dc); h != "" {
		t.Fatalf("adult after it was shown %q", h)
	}
	if h := hint(w.ac); h != "create" {
		t.Fatalf("admin, the adult's seen it %q", h)
	}

	// with a Family there is nothing to hint at, whoever has not seen it
	w.families()
	for name, c := range map[string]*http.Cookie{"admin": w.ac, "adult": w.pc, "stranger": w.xc, "kid": w.kc} {
		if h := hint(c); h != "" {
			t.Fatalf("%s with a Family %q", name, h)
		}
	}
}

func TestPairTargetedSwitch(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	e := w.e
	st := e.startFor("tv-signin-01", w.d.ID)

	d := e.pairLookup(st.Code, w.dc)
	if d.Target == nil || d.Target.ID != w.d.ID || d.Target.Name != "Daria" || d.Target.Avatar == "" || d.Target.IsFamily || d.Target.IsKid || !d.Target.HasPassword {
		t.Fatalf("target %+v", d.Target)
	}
	if len(d.Choices) != 1 || d.Choices[0].ID != w.d.ID || d.Choices[0].Kind != "self" || d.Selected != w.d.ID {
		t.Fatalf("choices %+v", d)
	}

	// the phone that knows nothing of the target sends 0 and it is the target
	if rec := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, 0), w.dc); rec.Code != 200 {
		t.Fatalf("approve %d %s", rec.Code, rec.Body)
	}
	if u := e.approvedAs(st.Secret); u["id"] != float64(w.d.ID) {
		t.Fatalf("signed in as %v", u)
	}

	// naming the target is the same
	st2 := e.startFor("tv-signin-02", w.d.ID)
	if rec := e.do("POST", "/api/auth/pair/approve", codeBody(st2.Code, w.d.ID), w.dc); rec.Code != 200 {
		t.Fatalf("approve naming the target %d %s", rec.Code, rec.Body)
	}

	// another profile than the one the TV waits for is refused, and says so
	st3 := e.startFor("tv-signin-03", w.d.ID)
	rec := e.do("POST", "/api/auth/pair/approve", codeBody(st3.Code, w.a.ID), w.dc)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "Телевизор ждёт вход в «Daria»") {
		t.Fatalf("approve for another profile %d %s", rec.Code, rec.Body)
	}
	// not even the administrator may, by the phone's pick
	if rec := e.do("POST", "/api/auth/pair/approve", codeBody(st3.Code, w.k.ID), w.ac); rec.Code != 409 {
		t.Fatalf("admin for another profile %d %s", rec.Code, rec.Body)
	}
	e.pending(st3.Secret)
	// … but may sign the TV in to the profile it waits for
	if rec := e.do("POST", "/api/auth/pair/approve", codeBody(st3.Code, 0), w.ac); rec.Code != 200 {
		t.Fatalf("admin for the target %d %s", rec.Code, rec.Body)
	}
	if u := e.approvedAs(st3.Secret); u["id"] != float64(w.d.ID) {
		t.Fatalf("signed in as %v", u)
	}
}

// Review Focus 1: an app that does not know about targets sends userId 0 for
// a request bound to a Family; the Family is what the TV gets, if Daria may
// open it.
func TestPairOldPhoneApprovesTargetFamily(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	st := e.startFor("tv-signin-01", w.f.ID)

	rec := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, 0), w.xc)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "Подтвердить вход в «Семья» может участник «Семьи» или администратор") {
		t.Fatalf("stranger %d %s", rec.Code, rec.Body)
	}
	e.pending(st.Secret)

	rec = e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, 0), w.dc)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"userId":`+strconv.FormatInt(w.f.ID, 10)) {
		t.Fatalf("Daria %d %s", rec.Code, rec.Body)
	}
	if u := e.approvedAs(st.Secret); u["id"] != float64(w.f.ID) || u["isFamily"] != true {
		t.Fatalf("the TV is signed in as %v, not the Family", u)
	}
}

// Review Focus 2: removed from the Family between the lookup and the
// approval.
func TestPairMemberRemovedBeforeApprove(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	ctx := context.Background()
	st := e.pairStart(tvStart)
	bound := e.startFor("tv-signin-02", w.f.ID)

	for _, c := range e.pairLookup(st.Code, w.dc).Choices {
		if c.ID == w.f.ID && c.Disabled {
			t.Fatalf("the Family is closed to a member: %+v", c)
		}
	}
	if err := e.store.SetFamilyMember(ctx, w.f.ID, w.d.ID, false); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, code string
		userID     int64
	}{{"picked", st.Code, w.f.ID}, {"bound", bound.Code, 0}} {
		rec := e.do("POST", "/api/auth/pair/approve", codeBody(c.code, c.userID), w.dc)
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), "Подтвердить вход в «Семья» может участник «Семьи» или администратор") {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	e.pending(st.Secret)
	e.pending(bound.Secret)
}

// Review Focus 3: the rules for a TV outside the home are those of the
// profile it signs in to. A member's password does not open a Family
// without one.
func TestPairRemoteFamilyRules(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	e.peer = "8.8.8.8:4000"
	st := e.pairStart(tvStart)
	e.peer = ""

	l := e.pairLookup(st.Code, w.dc)
	if !l.Remote {
		t.Fatalf("lookup %+v", l)
	}
	for _, c := range l.Choices {
		if want := c.ID == w.g.ID; c.Disabled != want || (want && c.Reason != "remote-passwordless") {
			t.Fatalf("remote lookup, %+v", c)
		}
	}
	rec := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, w.g.ID), w.dc)
	if rec.Code != 403 || rec.Header().Get("X-Vault-Error") != "remote-passwordless" {
		t.Fatalf("Family without a password %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	e.pending(st.Secret)
	if rec := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, w.f.ID), w.dc); rec.Code != 200 {
		t.Fatalf("Family with a password %d %s", rec.Code, rec.Body)
	}
	if u := e.approvedAs(st.Secret); u["id"] != float64(w.f.ID) {
		t.Fatalf("signed in as %v", u)
	}

	// the same for a request bound to the Family without a password
	e.peer = "8.8.8.8:4000"
	b := e.startFor("tv-signin-02", w.g.ID)
	e.peer = ""
	rec = e.do("POST", "/api/auth/pair/approve", codeBody(b.Code, 0), w.dc)
	if rec.Code != 403 || rec.Header().Get("X-Vault-Error") != "remote-passwordless" {
		t.Fatalf("bound %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	e.pending(b.Secret)
}

func TestPairStartUnknownTarget(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	e := w.e
	managed, err := e.store.CreateManaged(context.Background(), w.d.ID, "Гостиная")
	if err != nil {
		t.Fatal(err)
	}
	service, _, err := e.store.CreateService(context.Background(), "robot")
	if err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]int64{"unknown": 9999, "negative": -1, "managed account": managed.ID, "service profile": service.ID} {
		b, _ := json.Marshal(map[string]any{"device": map[string]string{"id": "tv-signin-01"}, "userId": id})
		rec := e.do("POST", "/api/auth/pair/start", string(b), nil)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Нет такого профиля") {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// nothing was opened by the refusals
	var n int
	e.db.QueryRow(`SELECT COUNT(*) FROM device_pairings`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d requests after refused starts", n)
	}
}

// Review Focus 4: the profile the TV waits for is deleted while it shows the
// QR.
func TestPairTargetDeletedExpires(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	e := w.e
	st := e.startFor("tv-signin-01", w.d.ID)
	if err := e.store.Delete(context.Background(), w.d.ID); err != nil {
		t.Fatal(err)
	}
	rec := e.do("POST", "/api/auth/pair/lookup", codeBody(st.Code, 0), w.ac)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "Код не найден или устарел") {
		t.Fatalf("lookup %d %s", rec.Code, rec.Body)
	}
	if code, out := e.pairPoll(st.Secret); code != 410 || out["status"] != "expired" {
		t.Fatalf("poll %d %v", code, out)
	}
}

func TestPairPasswordlessApproverRefusedForPasswordFamily(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	st := e.pairStart(tvStart)
	for name, c := range map[string]*http.Cookie{"member without a password": w.pc, "administrator without a password": w.a0c} {
		rec := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, w.f.ID), c)
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), "У «Семья» есть пароль. Задайте пароль своему профилю") {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	e.pending(st.Secret)
}

// The main anti-requirement: a kid never opens a Family, whichever way the
// request names it.
func TestPairKidCannotApproveFamily(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	const msg = "Детский профиль не может открыть «Семью»"

	st := e.pairStart(tvStart) // not bound: the kid picks the Family
	rec := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, w.f.ID), w.kc)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), msg) {
		t.Fatalf("picked: %d %s", rec.Code, rec.Body)
	}
	e.pending(st.Secret)

	b := e.startFor("tv-signin-02", w.f.ID) // bound: the phone sends 0
	rec = e.do("POST", "/api/auth/pair/approve", codeBody(b.Code, 0), w.kc)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), msg) {
		t.Fatalf("bound: %d %s", rec.Code, rec.Body)
	}
	rec = e.do("POST", "/api/auth/pair/approve", codeBody(b.Code, w.f.ID), w.kc)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), msg) {
		t.Fatalf("bound, named: %d %s", rec.Code, rec.Body)
	}
	e.pending(b.Secret)
}

func TestPairAdminStillApprovesPasswordFamily(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	st := e.pairStart(tvStart)
	if rec := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, w.f.ID), w.ac); rec.Code != 200 {
		t.Fatalf("approve %d %s", rec.Code, rec.Body)
	}
	if u := e.approvedAs(st.Secret); u["id"] != float64(w.f.ID) {
		t.Fatalf("signed in as %v", u)
	}
}
