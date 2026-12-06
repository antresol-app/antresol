package notify

import (
	"context"
	"encoding/json"
	"time"
)

// MaxFeed is the most messages PushFeed gives at once.
const MaxFeed = 50

// FeedItem is a message of a poll device as it waits in push_outbox: its id
// (the app asks for what comes after the last one it has), the message as
// the app would have decrypted it, and when it was made.
type FeedItem struct {
	ID        int64       `json:"id"`
	Message   PushMessage `json:"message"`
	CreatedAt time.Time   `json:"createdAt"`
}

// PushFeed is uid's messages in push_outbox after the id after, the oldest
// first, at most MaxFeed. A row that is not a message is passed over. Only
// what was made at or after since comes: the moment the asking device was
// registered, so a new app (or a reinstalled one) starts clean instead of
// receiving the week of messages the profile's other devices have read.
func (s *Service) PushFeed(ctx context.Context, uid, after int64, since time.Time) ([]FeedItem, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, json, created_at FROM push_outbox WHERE user_id=? AND id>? AND created_at>=? ORDER BY id LIMIT ?`,
		uid, after, since.Unix(), MaxFeed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FeedItem{}
	for rows.Next() {
		var it FeedItem
		var js string
		var at int64
		if err := rows.Scan(&it.ID, &js, &at); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(js), &it.Message); err != nil {
			s.log().Warn("notify: a push outbox row is not a message", "id", it.ID, "err", err)
			continue
		}
		it.CreatedAt = time.Unix(at, 0).UTC()
		out = append(out, it)
	}
	return out, rows.Err()
}
