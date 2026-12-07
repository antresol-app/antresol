package api

import (
	"context"
	"errors"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
)

// Who may sign a TV in to which profile, and what the phone is offered
// (pairingAPI.lookup shows the choices, pairingAPI.approve enforces them,
// both by pairRule).

// Why a profile may not be picked (pairChoice.Reason, the phone's key for
// what to say; "" for one that may).
const (
	reasonKid                = "kid"
	reasonFamilyPassword     = "family-password"
	reasonNotAllowed         = "not-allowed"
	reasonRemotePasswordless = "remote-passwordless"
)

// The kinds of a pairChoice.
const (
	kindSelf    = "self"
	kindFamily  = "family"
	kindProfile = "profile"
)

// The one-time «create a Family» hint (lookup's "hint"); "" for none.
const (
	hintCreate   = "create"
	hintAskAdmin = "ask-admin"
)

// pairRule decides whether approver may sign a TV in to target. reason is ""
// when it may; otherwise one of the reason* keys, and msg says it in the
// caller's language, for the person (the answer of approve, the note of
// lookup). remote: the TV asked from outside the home network. err is the
// store's.
//
// The rules are those of the profile the TV signs in to:
//   - a profile signs a TV in to itself (a kid too);
//   - a Family is opened by an administrator or an adult member of it; never
//     by a kid, whatever the Family's age limit; and when it has a password,
//     only by an approver who has one (the TV's token is then backed by a
//     password the approver knows). The last holds for an administrator too:
//     the store never makes one without a password, so this is depth;
//   - any other profile is signed in by an administrator; a kid may not,
//     whatever it names;
//   - a TV outside the home gets only a profile with a password (its native
//     token would not work there otherwise: auth.Guard).
func pairRule(ctx context.Context, users *auth.Store, approver, target auth.User, remote bool) (reason, msg string, err error) {
	switch {
	case target.ID == approver.ID:
	case target.IsFamily:
		switch {
		case approver.IsKid:
			return reasonKid, i18n.T(ctx, msgPairKidFamily), nil
		case target.HasPassword && !approver.HasPassword:
			return reasonFamilyPassword, i18n.T(ctx, "У «%s» есть пароль. Задайте пароль своему профилю, чтобы открывать «Семью» с телефона", target.Name), nil
		case approver.IsAdmin:
		default:
			member, err := users.IsFamilyMember(ctx, target.ID, approver.ID)
			if err != nil {
				return "", "", err
			}
			if !member {
				return reasonNotAllowed, msgNotFamilyMember(ctx, target), nil
			}
		}
	case approver.IsKid:
		return reasonKid, i18n.T(ctx, msgPairKid), nil
	case !approver.IsAdmin:
		return reasonNotAllowed, i18n.T(ctx, "Подтвердить вход в «%s» может только «%s» или администратор", target.Name, target.Name), nil
	}
	if remote && !target.HasPassword {
		return reasonRemotePasswordless, i18n.T(ctx, auth.MsgRemotePasswordless), nil
	}
	return "", "", nil
}

// msgNotFamilyMember is the refusal of someone who is no member of family
// (pairRule's, and that of a sign-in to it by a member's own password).
func msgNotFamilyMember(ctx context.Context, family auth.User) string {
	return i18n.T(ctx, "Подтвердить вход в «%s» может участник «Семьи» или администратор", family.Name)
}

// pairChoice is a profile the phone may offer for the TV.
type pairChoice struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
	Photo  string `json:"photo,omitempty"`
	// Kind: kindSelf (the approver), kindFamily or kindProfile.
	Kind  string `json:"kind"`
	IsKid bool   `json:"isKid"`
	// Members: the names of a Family's members, for the approver who may see
	// them (an administrator or an adult member).
	Members []string `json:"members,omitempty"`
	// Disabled: pairRule refuses it; Reason is its key and Note the text.
	Disabled bool   `json:"disabled"`
	Reason   string `json:"reason"`
	Note     string `json:"note"`
}

// pairTarget is the profile a TV's request is bound to, as lookup tells it.
type pairTarget struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Avatar      string `json:"avatar"`
	Photo       string `json:"photo,omitempty"`
	IsFamily    bool   `json:"isFamily"`
	IsKid       bool   `json:"isKid"`
	HasPassword bool   `json:"hasPassword"`
}

func pairTargetOf(t auth.User) pairTarget {
	return pairTarget{ID: t.ID, Name: t.Name, Avatar: t.Avatar, Photo: t.Photo, IsFamily: t.IsFamily, IsKid: t.IsKid, HasPassword: t.HasPassword}
}

// choiceOf is target as one of u's choices. names: the names of the people's
// profiles by id (a Family's members are shown by it).
func (p *pairingAPI) choiceOf(ctx context.Context, u, target auth.User, remote bool, names map[int64]string) (pairChoice, error) {
	c := pairChoice{ID: target.ID, Name: target.Name, Avatar: target.Avatar, Photo: target.Photo, Kind: kindProfile, IsKid: target.IsKid}
	switch {
	case target.ID == u.ID:
		c.Kind = kindSelf
	case target.IsFamily:
		c.Kind = kindFamily
	}
	reason, msg, err := pairRule(ctx, p.users, u, target, remote)
	if err != nil {
		return c, err
	}
	c.Reason, c.Note, c.Disabled = reason, msg, reason != ""
	if c.Kind == kindFamily && !u.IsKid {
		visible := u.IsAdmin
		if !visible {
			if visible, err = p.users.IsFamilyMember(ctx, target.ID, u.ID); err != nil {
				return c, err
			}
		}
		if visible {
			ids, err := p.users.FamilyMembers(ctx, target.ID)
			if err != nil {
				return c, err
			}
			for _, id := range ids {
				if n, ok := names[id]; ok { // a service profile is no one's name to show
					c.Members = append(c.Members, n)
				}
			}
		}
	}
	return c, nil
}

// choices are the profiles the phone of u may offer for the request, and
// the id of the one to offer first.
//
// A request bound to a profile has that one only, with the reason pairRule
// gives (the phone shows why it cannot be opened). Otherwise: u itself; the
// Families u is an adult member of (a kid is offered none); and, for an
// administrator, every other profile. The first is the first of the
// member's Families that may be opened, else u itself. auth.ErrNotFound: the
// bound profile is gone.
func (p *pairingAPI) choices(ctx context.Context, u auth.User, info auth.PairingInfo) ([]pairChoice, int64, error) {
	people, err := p.users.List(ctx)
	if err != nil {
		return nil, 0, err
	}
	byID := make(map[int64]auth.User, len(people))
	names := make(map[int64]string, len(people))
	for _, x := range people {
		byID[x.ID], names[x.ID] = x, x.Name
	}
	if info.TargetID != 0 {
		t, err := p.users.GetPerson(ctx, info.TargetID)
		if err != nil {
			return nil, 0, err
		}
		c, err := p.choiceOf(ctx, u, t, info.Remote, names)
		return []pairChoice{c}, t.ID, err
	}
	self, err := p.choiceOf(ctx, u, u, info.Remote, names)
	if err != nil {
		return nil, 0, err
	}
	out, selected := []pairChoice{self}, int64(0)
	if u.IsKid {
		return out, u.ID, nil
	}
	listed := map[int64]bool{u.ID: true}
	families, err := p.users.FamiliesOf(ctx, u.ID)
	if err != nil {
		return nil, 0, err
	}
	for _, id := range families {
		f, ok := byID[id]
		if !ok {
			continue
		}
		c, err := p.choiceOf(ctx, u, f, info.Remote, names)
		if err != nil {
			return nil, 0, err
		}
		out, listed[id] = append(out, c), true
		if selected == 0 && !c.Disabled {
			selected = id
		}
	}
	if u.IsAdmin {
		for _, x := range people {
			if listed[x.ID] {
				continue
			}
			c, err := p.choiceOf(ctx, u, x, info.Remote, names)
			if err != nil {
				return nil, 0, err
			}
			out = append(out, c)
		}
	}
	if selected == 0 {
		selected = u.ID
	}
	return out, selected, nil
}

// hint is what lookup tells u about creating a Family: hintCreate to an
// administrator, hintAskAdmin to an adult, "" to anyone else. It is told
// only while the server has no Family, only until the app says it showed it
// (pair/hint-seen: looking at the request does not use it up, so an app
// that cannot show it leaves it for one that can), never to a kid (it has
// nothing to do with a Family), and never on a request bound to a profile
// (a switch on a TV that is already signed in).
func (p *pairingAPI) hint(ctx context.Context, u auth.User, info auth.PairingInfo) (string, error) {
	if info.TargetID != 0 || u.IsKid {
		return "", nil
	}
	has, err := p.users.AnyFamily(ctx)
	if err != nil || has {
		return "", err
	}
	seen, err := p.users.FamilyHintSeen(ctx, u.ID)
	if errors.Is(err, auth.ErrNotFound) { // the profile was deleted a moment ago: nothing to tell it
		return "", nil
	}
	if err != nil || seen {
		return "", err
	}
	if u.IsAdmin {
		return hintCreate, nil
	}
	return hintAskAdmin, nil
}
