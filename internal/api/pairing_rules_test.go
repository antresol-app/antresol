package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
)

// pairPeople is a small household for the pairing rules: two Families, and
// who stands where. A is the first administrator (with a password), A0 an
// administrator whose password was removed behind the store's back, D (Daria)
// an adult with a password, P (Павел) an adult without one, K a kid, X an
// adult in no Family. F is a Family with a password (members D, P, K), G one
// without (members D, P).
type pairPeople struct {
	e                       *env
	a, a0, d, p, k, x, f, g auth.User
	ac, a0c, dc, pc, kc, xc *http.Cookie
}

// newPairPeople is newPairEnv with the people created; the Families are not
// (families adds them): the hint depends on there being none.
func newPairPeople(t *testing.T) *pairPeople {
	t.Helper()
	e, adminC := newPairEnv(t)
	ctx := context.Background()
	mk := func(n auth.NewUser) auth.User {
		u, err := e.store.CreateUser(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	w := &pairPeople{e: e, ac: adminC}
	var err error
	if w.a, err = e.store.Get(ctx, 1); err != nil {
		t.Fatal(err)
	}
	w.d = mk(auth.NewUser{Name: "Daria", Password: "daria-pw"})
	w.p = mk(auth.NewUser{Name: "Павел"})
	w.k = mk(auth.NewUser{Name: "Маша", Password: "masha-pw", IsKid: true})
	w.x = mk(auth.NewUser{Name: "Гость", Password: "guest-pw"})
	w.a0 = mk(auth.NewUser{Name: "Ада", Password: "ada-admin-pw", IsAdmin: true})
	// the store never makes an administrator without a password; one that
	// has lost it is what the rule must still refuse for a Family with one
	if _, err := e.db.Exec(`UPDATE users SET password_hash=NULL WHERE id=?`, w.a0.ID); err != nil {
		t.Fatal(err)
	}
	if w.a0, err = e.store.Get(ctx, w.a0.ID); err != nil || w.a0.HasPassword || !w.a0.IsAdmin {
		t.Fatalf("passwordless admin fixture: %+v %v", w.a0, err)
	}
	ss := auth.NewSessions(e.db)
	cookie := func(u auth.User) *http.Cookie {
		tok, err := ss.Create(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: auth.CookieName, Value: tok}
	}
	w.dc, w.pc, w.kc, w.xc, w.a0c = cookie(w.d), cookie(w.p), cookie(w.k), cookie(w.x), cookie(w.a0)
	return w
}

// families adds F and G with their members.
func (w *pairPeople) families() {
	w.e.t.Helper()
	ctx := context.Background()
	mk := func(name, password string, members ...auth.User) auth.User {
		f, err := w.e.store.CreateUser(ctx, auth.NewUser{Name: name, Password: password, Family: true})
		if err != nil {
			w.e.t.Fatal(err)
		}
		for _, m := range members {
			if err := w.e.store.SetFamilyMember(ctx, f.ID, m.ID, true); err != nil {
				w.e.t.Fatal(err)
			}
		}
		return f
	}
	w.f = mk("Семья", "family-pw", w.d, w.p, w.k)
	w.g = mk("Дача", "", w.d, w.p)
}

func TestPairRule(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	ctx := context.Background()
	rows := []struct {
		name             string
		approver, target auth.User
		remote           bool
		want             string
	}{
		{"member with a password opens the Family", w.d, w.f, false, ""},
		{"member without a password cannot open a Family with one", w.p, w.f, false, "family-password"},
		{"a kid never opens the Family", w.k, w.f, false, "kid"},
		{"a stranger cannot open the Family", w.x, w.f, false, "not-allowed"},
		{"an administrator opens the Family", w.a, w.f, false, ""},
		{"an administrator without a password cannot open a Family with one", w.a0, w.f, false, "family-password"},

		{"member without a password opens a Family without one", w.p, w.g, false, ""},
		{"a kid never opens a Family without a password", w.k, w.g, false, "kid"},

		{"to itself", w.d, w.d, false, ""},
		{"a kid to itself", w.k, w.k, false, ""},
		{"an adult for another profile", w.d, w.x, false, "not-allowed"},
		{"an adult for a kid", w.d, w.k, false, "not-allowed"},
		{"a kid for an adult", w.k, w.d, false, "kid"},
		{"an administrator for an adult", w.a, w.d, false, ""},
		{"an administrator for a kid", w.a, w.k, false, ""},

		{"remote: a member with a password, Family without one", w.d, w.g, true, "remote-passwordless"},
		{"remote: a member with a password, Family with one", w.d, w.f, true, ""},
		{"remote: itself without a password", w.p, w.p, true, "remote-passwordless"},
		{"remote: itself with a password", w.d, w.d, true, ""},
		{"remote: an administrator for a passwordless adult", w.a, w.p, true, "remote-passwordless"},
		{"remote: the role is refused before the remoteness", w.x, w.g, true, "not-allowed"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			reason, msg, err := pairRule(ctx, w.e.store, r.approver, r.target, r.remote)
			if err != nil {
				t.Fatal(err)
			}
			if reason != r.want {
				t.Fatalf("reason %q, want %q (%q)", reason, r.want, msg)
			}
			if (reason == "") != (msg == "") {
				t.Fatalf("reason %q with message %q", reason, msg)
			}
		})
	}
}

// The refusal says what to do, in the caller's language, and names the
// profile where the text has a place for it.
func TestPairRuleMessages(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	ru := context.Background()
	en := i18n.WithLanguage(ru, i18n.EN)
	for _, c := range []struct {
		approver, target auth.User
		ru, en           string
	}{
		{w.k, w.f, "Детский профиль не может открыть «Семью»", "A kid profile cannot open a Family"},
		{w.p, w.f, "У «Семья» есть пароль. Задайте пароль своему профилю, чтобы открывать «Семью» с телефона",
			"“Семья” has a password. Set a password for your profile to open the Family from a phone"},
		{w.x, w.f, "Подтвердить вход в «Семья» может участник «Семьи» или администратор",
			"Only a Family member or an administrator can approve a sign-in to “Семья”"},
		{w.k, w.d, "Детский профиль может подтвердить вход только в свой профиль", "A kid profile can only approve a sign-in to itself"},
		{w.x, w.d, "Подтвердить вход в «Daria» может только «Daria» или администратор",
			"Only “Daria” or an administrator can approve a sign-in to “Daria”"},
	} {
		if _, msg, _ := pairRule(ru, w.e.store, c.approver, c.target, false); msg != c.ru {
			t.Errorf("ru: %q, want %q", msg, c.ru)
		}
		if _, msg, _ := pairRule(en, w.e.store, c.approver, c.target, false); msg != c.en {
			t.Errorf("en: %q, want %q", msg, c.en)
		}
	}
}
