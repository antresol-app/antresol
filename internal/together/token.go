package together

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

// nbfSkew is how far before now a token is already valid: the clocks of the
// server and of the voice service need not agree to the second.
const nbfSkew = 10 * time.Second

// videoGrant is the voice service's grant of a token: one room, to join, to
// speak, to listen and to send data (the sync and reactions travel as data).
type videoGrant struct {
	Room           string `json:"room"`
	RoomJoin       bool   `json:"roomJoin"`
	CanPublish     bool   `json:"canPublish"`
	CanSubscribe   bool   `json:"canSubscribe"`
	CanPublishData bool   `json:"canPublishData"`
}

// roomClaims is the payload; the field order is the order in the token.
type roomClaims struct {
	Iss   string     `json:"iss"`
	Sub   string     `json:"sub"`
	Name  string     `json:"name"`
	Nbf   int64      `json:"nbf"`
	Exp   int64      `json:"exp"`
	Video videoGrant `json:"video"`
}

var jwtHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

// RoomToken is the JWT (HS256) a profile joins the voice service's room
// with: issuer is the service's API key, identity is the profile's, the
// token works from 10 s before now for ttl. Only the standard library: the
// core carries no WebRTC or JWT module.
func RoomToken(key, secret, room, identity, name string, ttl time.Duration, now time.Time) (string, error) {
	if key == "" || secret == "" || room == "" || identity == "" {
		return "", errors.New("together: a room token needs a key, a secret, a room and an identity")
	}
	if ttl <= 0 {
		return "", errors.New("together: a room token needs a positive lifetime")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(roomClaims{
		Iss: key, Sub: identity, Name: name,
		Nbf: now.Add(-nbfSkew).Unix(), Exp: now.Add(ttl).Unix(),
		Video: videoGrant{Room: room, RoomJoin: true, CanPublish: true, CanSubscribe: true, CanPublishData: true},
	})
	if err != nil {
		return "", err
	}
	signing := jwtHeader + "." + base64.RawURLEncoding.EncodeToString(bytes.TrimRight(buf.Bytes(), "\n"))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signing))
	return signing + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}
