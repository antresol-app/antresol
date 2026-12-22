package notify

import (
	"testing"
	"time"
)

func TestPushFeed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.user(t, "Аня", false, false)
	b := f.user(t, "Боря", false, false)
	add := func(uid int64, js string) int64 {
		t.Helper()
		res, err := f.db.Exec(`INSERT INTO push_outbox(user_id, json, created_at) VALUES(?,?,?)`, uid, js, f.clock.Unix())
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	one := add(a.ID, `{"title":"один","group":"g1"}`)
	add(b.ID, `{"title":"чужое"}`)
	add(a.ID, `not json`)
	three := add(a.ID, `{"title":"три","body":"текст"}`)

	got, err := f.svc.PushFeed(f.ctx, a.ID, 0, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != one || got[0].Message.Title != "один" || got[0].Message.Group != "g1" ||
		got[1].ID != three || got[1].Message.Body != "текст" || !got[0].CreatedAt.Equal(f.clock) {
		t.Fatalf("feed %+v: want the profile's two messages, the oldest first, the damaged row passed over", got)
	}
	if got, err = f.svc.PushFeed(f.ctx, a.ID, one, time.Time{}); err != nil || len(got) != 1 || got[0].ID != three {
		t.Fatalf("after %d: %+v, %v", one, got, err)
	}
	if got, err = f.svc.PushFeed(f.ctx, a.ID, three, time.Time{}); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("after the last: %#v, %v", got, err)
	}
	for i := 0; i < MaxFeed+5; i++ {
		add(b.ID, `{"title":"m"}`)
	}
	if got, err = f.svc.PushFeed(f.ctx, b.ID, 0, time.Time{}); err != nil || len(got) != MaxFeed {
		t.Fatalf("%d messages, %v, want %d", len(got), err, MaxFeed)
	}
}

// A device is told of what was made at or after the moment it registered.
func TestPushFeedSince(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	add := func(title string, at time.Time) int64 {
		t.Helper()
		res, err := f.db.Exec(`INSERT INTO push_outbox(user_id, json, created_at) VALUES(?,?,?)`, u.ID, `{"title":"`+title+`"}`, at.Unix())
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	since := f.clock
	add("old", since.Add(-time.Hour))
	add("a second before", since.Add(-time.Second))
	same := add("the same second", since)
	later := add("later", since.Add(time.Minute))
	got, err := f.svc.PushFeed(f.ctx, u.ID, 0, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != same || got[1].ID != later {
		t.Fatalf("feed %+v, want the message of the same second and the later one", got)
	}
	if got, err = f.svc.PushFeed(f.ctx, u.ID, 0, since.Add(time.Hour)); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("feed since an hour later: %#v, %v", got, err)
	}
}
