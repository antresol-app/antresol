package notify

import "testing"

func TestPushFeed(t *testing.T) {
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

	got, err := f.svc.PushFeed(f.ctx, a.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != one || got[0].Message.Title != "один" || got[0].Message.Group != "g1" ||
		got[1].ID != three || got[1].Message.Body != "текст" || !got[0].CreatedAt.Equal(f.clock) {
		t.Fatalf("feed %+v: want the profile's two messages, the oldest first, the damaged row passed over", got)
	}
	if got, err = f.svc.PushFeed(f.ctx, a.ID, one); err != nil || len(got) != 1 || got[0].ID != three {
		t.Fatalf("after %d: %+v, %v", one, got, err)
	}
	if got, err = f.svc.PushFeed(f.ctx, a.ID, three); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("after the last: %#v, %v", got, err)
	}
	for i := 0; i < MaxFeed+5; i++ {
		add(b.ID, `{"title":"m"}`)
	}
	if got, err = f.svc.PushFeed(f.ctx, b.ID, 0); err != nil || len(got) != MaxFeed {
		t.Fatalf("%d messages, %v, want %d", len(got), err, MaxFeed)
	}
}
