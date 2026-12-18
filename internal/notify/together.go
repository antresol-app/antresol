package notify

import (
	"context"
	"strconv"
	"time"

	"github.com/antresol-app/antresol/internal/i18n"
)

// Together is the invitation to watch a title together («Смотреть вместе»):
// someone is waiting for the answer, so it is told at once — by push
// (pushFast) and in a linked Telegram chat (telegram_instant.go), never by a
// letter or in a digest — to an adult and to a kid (who has no Telegram).
// Its one switch is the push one; it is on by default, and offered at all
// only where Watch Together is set up (Service.TogetherOn).
const Together = "together"

// pushFast are the topics told at once: no settling, no quiet hours, not
// counted in the hour's messages, let go unsent when old (pushTogetherTTL).
var pushFast = map[string]bool{Together: true}

func init() {
	headings[Together] = func(l string) string { return i18n.TL(l, "Смотреть вместе") }
}

// Invitation is an asking to a session of «Смотреть вместе».
type Invitation struct {
	SessionID int64
	UserID    int64     // who is asked
	From      string    // who asks (a name)
	Title     string    // what to watch
	InvitedAt time.Time // when the invitation was made: asking again is a new invitation
}

// TogetherKey is the key of uid's invitation to session id made at invitedAt
// (to the millisecond): a profile asked again after «Позже», after leaving or
// when the first invitation went out of date has a new invitation, whose
// message the old one's row does not hold back.
func TogetherKey(sessionID, uid int64, invitedAt time.Time) string {
	return "together:" + strconv.FormatInt(sessionID, 10) + ":" + strconv.FormatInt(uid, 10) + ":" +
		strconv.FormatInt(invitedAt.UnixMilli(), 10)
}

// TogetherInvited tells the profile of an invitation, in the language of
// each of its devices, when it has an app (and the topic on). The same
// invitation is told once. The message opens the session's page.
func (s *Service) TogetherInvited(ctx context.Context, in Invitation) error {
	if s == nil {
		return nil
	}
	line := func(lang string) string {
		return i18n.TL(lang, "%s зовёт смотреть «%s»", in.From, in.Title)
	}
	_, err := s.Enqueue(ctx, Event{UserID: in.UserID, Topic: Together, Key: TogetherKey(in.SessionID, in.UserID, in.InvitedAt),
		Data: Data{Title: in.Title, From: in.From, Path: "/together/" + strconv.FormatInt(in.SessionID, 10),
			Subject: map[string]string{i18n.RU: line(i18n.RU), i18n.EN: line(i18n.EN)}}})
	return err
}

// TogetherAnswered is the profile's answer to its invitation made at
// invitedAt (it came in, or said later): a message about it that has not
// gone yet is not sent.
func (s *Service) TogetherAnswered(ctx context.Context, sessionID, uid int64, invitedAt time.Time) error {
	return s.SeenKeyAll(ctx, TogetherKey(sessionID, uid, invitedAt))
}
