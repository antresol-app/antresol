package notify

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

// PushMessage is what a push notification says, as the app reads it once
// decrypted: Title and Body, the app page it opens (Link), the group the
// app sends back when it is opened (Group, groupOf; "" for a summary of
// several), the notification's thread, a TMDB poster, and for a kid's
// request waiting for an answer the Category "request" and the RequestID.
type PushMessage struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	Link      string `json:"link"`
	Group     string `json:"group"`
	Category  string `json:"category"`
	RequestID int64  `json:"requestId"`
	ThreadID  string `json:"threadId"`
	Poster    string `json:"poster"`
}

// A message is sealed for one device: AES-256-GCM with the device's key,
// a random 12-byte nonce, and the device's kid as the associated data (a
// message sealed for one device does not open as another's). The
// ciphertext is base64 (standard) of nonce ‖ ciphertext ‖ tag.

// ErrPushOpen: a ciphertext that does not open with the key and kid.
var ErrPushOpen = errors.New("notify: the push message does not open")

const pushNonceLen = 12

// Seal encrypts m for the device with key (32 bytes) and kid.
func Seal(key []byte, kid string, m PushMessage) (string, error) {
	aead, err := pushAEAD(key)
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	out := make([]byte, pushNonceLen, pushNonceLen+len(plain)+aead.Overhead())
	if _, err := rand.Read(out); err != nil {
		return "", err
	}
	out = aead.Seal(out, out[:pushNonceLen], plain, []byte(kid))
	return base64.StdEncoding.EncodeToString(out), nil
}

// Open decrypts what Seal made for the device with key and kid.
func Open(key []byte, kid, ciphertext string) (PushMessage, error) {
	aead, err := pushAEAD(key)
	if err != nil {
		return PushMessage{}, err
	}
	raw, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil || len(raw) < pushNonceLen+aead.Overhead() {
		return PushMessage{}, ErrPushOpen
	}
	plain, err := aead.Open(nil, raw[:pushNonceLen], raw[pushNonceLen:], []byte(kid))
	if err != nil {
		return PushMessage{}, ErrPushOpen
	}
	var m PushMessage
	if err := json.Unmarshal(plain, &m); err != nil {
		return PushMessage{}, ErrPushOpen
	}
	return m, nil
}

func pushAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != pushKeyLen {
		return nil, ErrBadKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// ErrPushTooBig: a message that does not fit the relay whatever of its text
// is cut away.
var ErrPushTooBig = errors.New("notify: the push message is too big for the relay")

// maxPushCipher is the longest ciphertext (its base64 text) sent: the relay
// takes 3000 characters, a few are left over.
const maxPushCipher = 2900

// sealFit is Seal for a message that goes to the relay: the text counts in
// characters (120 and 500), but JSON writes «<», «>» and «&» in six bytes,
// an emoji takes four and base64 adds a third, so one that comes out longer
// than maxPushCipher has its body, and when that is gone its title, cut
// shorter until it fits. ErrPushTooBig when it never does.
func sealFit(key []byte, kid string, m PushMessage) (string, error) {
	ct, err := Seal(key, kid, m)
	for err == nil && len(ct) > maxPushCipher {
		field := &m.Body
		if *field == "" {
			field = &m.Title
		}
		n := utf8.RuneCountInString(*field)
		if n == 0 {
			return "", ErrPushTooBig
		}
		// in proportion to the excess, and at least a character off
		if keep := min(n-1, n*maxPushCipher/len(ct)); keep > 1 {
			*field = pushTrim(*field, keep)
		} else {
			*field = ""
		}
		ct, err = Seal(key, kid, m)
	}
	return ct, err
}
