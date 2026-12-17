package together

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("%q is not base64url without padding: %v", s, err)
	}
	return b
}

func TestRoomTokenClaims(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	tok, err := RoomToken("key1", "s3cret", "t9", "u5", "Мама & папа", 6*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("%d parts", len(parts))
	}
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(mac.Sum(nil), b64(t, parts[2])) {
		t.Fatal("signature does not match HMAC-SHA256 of header.payload")
	}
	if got := string(b64(t, parts[0])); got != `{"alg":"HS256","typ":"JWT"}` {
		t.Fatalf("header %s", got)
	}
	var c struct {
		Iss, Sub, Name string
		Nbf, Exp       int64
		Video          struct {
			Room                                               string
			RoomJoin, CanPublish, CanSubscribe, CanPublishData bool
		}
	}
	if err := json.Unmarshal(b64(t, parts[1]), &c); err != nil {
		t.Fatal(err)
	}
	if c.Iss != "key1" || c.Sub != "u5" || c.Name != "Мама & папа" {
		t.Fatalf("%+v", c)
	}
	if c.Video.Room != "t9" || !c.Video.RoomJoin || !c.Video.CanPublish || !c.Video.CanSubscribe || !c.Video.CanPublishData {
		t.Fatalf("grant %+v", c.Video)
	}
	if c.Exp-c.Nbf != int64((6*time.Hour+10*time.Second)/time.Second) || c.Nbf != now.Unix()-10 {
		t.Fatalf("nbf %d exp %d", c.Nbf, c.Exp)
	}
}

// The expected string was made by hand, apart from the code, the way jwt.io
// does it: base64url (no padding) of the header and of the payload below,
// joined with a dot, signed with HMAC-SHA256 under the secret, the signature
// base64url too (Python: hmac.new(secret, h+"."+p, sha256).digest()).
//
//	header  {"alg":"HS256","typ":"JWT"}
//	payload {"iss":"APIkey","sub":"u7","name":"Мама","nbf":1797508790,"exp":1797530400,
//	         "video":{"room":"t42","roomJoin":true,"canPublish":true,
//	                  "canSubscribe":true,"canPublishData":true}}
//	secret  secretsecretsecretsecretsecret00
//	now     2026-12-17T12:00:00Z, ttl 6 h
func TestRoomTokenGolden(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	got, err := RoomToken("APIkey", "secretsecretsecretsecretsecret00", "t42", "u7", "Мама", 6*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	const want = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9." +
		"eyJpc3MiOiJBUElrZXkiLCJzdWIiOiJ1NyIsIm5hbWUiOiLQnNCw0LzQsCIsIm5iZiI6MTc5NzUwODc5MCwiZXhwIjoxNzk3NTMwNDAwLCJ2aWRlbyI6eyJyb29tIjoidDQyIiwicm9vbUpvaW4iOnRydWUsImNhblB1Ymxpc2giOnRydWUsImNhblN1YnNjcmliZSI6dHJ1ZSwiY2FuUHVibGlzaERhdGEiOnRydWV9fQ." +
		"yf1tS2tPliY5J8IqLFec4S07ZWlFQ6-NJfPAH_Gcb90"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
}

func TestRoomTokenRefusesEmptyParts(t *testing.T) {
	now := time.Now()
	for _, c := range []struct{ key, secret, room, id string }{
		{"", "s", "r", "i"}, {"k", "", "r", "i"}, {"k", "s", "", "i"}, {"k", "s", "r", ""},
	} {
		if _, err := RoomToken(c.key, c.secret, c.room, c.id, "n", time.Hour, now); err == nil {
			t.Errorf("%+v: no error", c)
		}
	}
	if _, err := RoomToken("k", "s", "r", "i", "n", 0, now); err == nil {
		t.Error("zero ttl: no error")
	}
}
