package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"testing"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/auth"
)

// famFix: the progress fixture with a Family profile whose members are
// set by the test.
type famFix struct {
	*progFix
	family int64
}

func newFamFix(t *testing.T) *famFix {
	t.Helper()
	f := &famFix{progFix: newProgFix(t)}
	u, err := f.store.CreateUser(context.Background(), auth.NewUser{Name: "Семья", Family: true})
	if err != nil {
		t.Fatal(err)
	}
	f.family = u.ID
	return f
}

func (f *famFix) member(id int64, member bool) {
	f.t.Helper()
	if err := f.store.SetFamilyMember(context.Background(), f.family, id, member); err != nil {
		f.t.Fatal(err)
	}
}

// targets calls GET /family/write-targets as the addon of tok.
func (f *famFix) targets(tok string, userID int64, want int) (out struct {
	Members []addonkit.User `json:"members"`
}, body string) {
	f.t.Helper()
	body = f.get(tok, "/family/write-targets?userId="+url.QueryEscape(fmt.Sprint(userID)), want, &out)
	return out, body
}

func names(us []addonkit.User) []string {
	out := []string{}
	for _, u := range us {
		out = append(out, u.Name)
	}
	return out
}

// The addon asks whom to write a Family's place to: the Family's members
// (not kids, not service profiles), as profiles with the stable uid; a
// member hiding its progress is still one, since that closes reading only.
func TestCoreAPIWriteTargets(t *testing.T) {
	t.Parallel()
	f := newFamFix(t)
	ctx := context.Background()

	// no members by default
	if out, body := f.targets("tok-prog", f.family, 200); out.Members == nil || len(out.Members) != 0 {
		t.Fatalf("no members: %s", body)
	}

	svc, _, err := f.store.CreateService(ctx, "Робот")
	if err != nil {
		t.Fatal(err)
	}
	hide := true
	if err := f.store.Update(ctx, f.masha, auth.UserPatch{HideProgress: &hide}); err != nil {
		t.Fatal(err)
	}
	f.member(f.masha, true)
	f.member(f.vasya, true) // a kid: online is closed to kids
	f.member(f.admin, true)
	f.member(svc.ID, true) // a machine: its writes are dropped
	out, _ := f.targets("tok-prog", f.family, 200)
	if got := slices.Sorted(slices.Values(names(out.Members))); !slices.Equal(got, []string{"Маша", "Папа"}) {
		t.Fatalf("members = %v, want Маша and Папа (the kid and the service profile are left out)", got)
	}
	for _, m := range out.Members {
		if m.UID == "" || m.IsKid || m.ID == f.family {
			t.Errorf("member %+v", m)
		}
	}
	// without the permission the same call is 403
	f.get("tok-lib", fmt.Sprintf("/family/write-targets?userId=%d", f.family), 403, nil)

	// a managed account of a member is no member and no target
	if _, err := f.store.CreateManaged(ctx, f.masha, "Гостиная"); err != nil {
		t.Fatal(err)
	}
	out, _ = f.targets("tok-prog", f.family, 200)
	if got := names(out.Members); len(got) != 2 {
		t.Fatalf("after a managed account: %v", got)
	}

	// a member removed is no target
	f.member(f.masha, false)
	out, _ = f.targets("tok-prog", f.family, 200)
	if got := names(out.Members); len(got) != 1 || got[0] != "Папа" {
		t.Fatalf("after removal: %v", got)
	}
}

// A profile that is not a Family has no targets; an unknown or missing one
// is 400 «Нет такого профиля»; a kid's own profile is no Family either.
func TestCoreAPIWriteTargetsNotFamily(t *testing.T) {
	t.Parallel()
	f := newFamFix(t)
	f.member(f.masha, true)
	for _, id := range []int64{f.masha, f.vasya, f.admin} {
		if out, body := f.targets("tok-prog", id, 200); out.Members == nil || len(out.Members) != 0 {
			t.Errorf("profile %d: %s", id, body)
		}
	}
	for _, q := range []string{"", "?userId=", "?userId=0", "?userId=-3", "?userId=x", "?userId=99999"} {
		body := f.get("tok-prog", "/family/write-targets"+q, 400, nil)
		if got := progErrText(t, body); got != "Нет такого профиля" {
			t.Errorf("%q: error %q", q, got)
		}
	}
}

// Without the progress permission it is 403 before anything is looked
// at, and the answer holds nothing of the Family.
func TestCoreAPIWriteTargetsNeedsProgress(t *testing.T) {
	t.Parallel()
	f := newFamFix(t)
	f.member(f.masha, true)
	for _, tok := range []string{"tok-lib", "tok-hello", "tok-ppl", "tok-both"} {
		body := f.get(tok, fmt.Sprintf("/family/write-targets?userId=%d", f.family), 403, nil)
		var e struct{ Members json.RawMessage }
		if json.Unmarshal([]byte(body), &e) != nil || len(e.Members) != 0 {
			t.Errorf("%s: %s", tok, body)
		}
	}
	if w := f.do("GET", fmt.Sprintf("/api/addon-core/v1/family/write-targets?userId=%d", f.family), "", nil); w.Code != 401 {
		t.Fatalf("no token: %d", w.Code)
	}
}
