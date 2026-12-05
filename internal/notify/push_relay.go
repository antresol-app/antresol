package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/version"
)

// Push goes to a phone through a relay: a small service that holds the keys
// to Apple's and Google's push services, which a self-hosted server cannot
// have. The server hands it a device's token and a message that is already
// encrypted for that device (so the relay and the services see only a
// ciphertext) and the relay passes it on.
//
// The relay is spoken to over one request, POST {relay}/v1/push with a JSON
// body (RelayMsg). It answers 202 when it took the message, 410 when the
// token is dead (the app was removed), 400 when the request is wrong (not
// worth sending again), and 429, 5xx or nothing when it cannot be done now.

// DefaultPushRelay is the relay's address when none is set. It is empty:
// push stays off until an address is chosen (VAULT_PUSH_RELAY_URL), here or
// in the environment.
const DefaultPushRelay = ""

// PushRelayEnv is the environment variable that names the relay: an
// http(s) address, or "off" for no push at all. Empty takes DefaultPushRelay.
const PushRelayEnv = "VAULT_PUSH_RELAY_URL"

// What a relay says of a message that was not taken. The error of Send is
// one of these (errors.Is), with the detail wrapped beside it.
var (
	// ErrPushGone: the token is dead, the app is no longer there. The device
	// is to be dropped (DropPushToken).
	ErrPushGone = errors.New("notify: the push token is dead")
	// ErrPushRejected: the relay refused the request itself; sending it
	// again would get the same answer.
	ErrPushRejected = errors.New("notify: the push relay refused the message")
	// ErrPushRetry: the relay or the way to it failed (a busy relay, a 5xx,
	// no connection); a later try may do.
	ErrPushRetry = errors.New("notify: the push relay is not reachable now")
)

// RelayMsg is one message to one device, as the relay takes it. With a
// Ciphertext it is a visible notification; without, only the number on the
// icon (Badge) and a sync nudge. Kid names the device's key to the app (the
// associated data of the encryption); CollapseID makes a newer message of
// the same id replace the older one, ThreadID groups notifications; both are
// at most 64 characters.
type RelayMsg struct {
	Platform   string `json:"platform"`
	Token      string `json:"token"`
	Kid        string `json:"kid"`
	Ciphertext string `json:"ciphertext,omitempty"`
	Badge      int    `json:"badge"`
	CollapseID string `json:"collapseId"`
	ThreadID   string `json:"threadId"`
}

// Relay carries a RelayMsg to a push service. Send returns nil when the
// relay took the message, or an error that is ErrPushGone, ErrPushRejected
// or ErrPushRetry; when ctx ends first, the error of ctx, which is no
// failure of the relay.
type Relay interface {
	Send(ctx context.Context, m RelayMsg) error
}

// relayTimeout is how long one request to the relay may take when the
// caller gives no client of its own.
const relayTimeout = 15 * time.Second

// maxRelayReply is how much of a relay's answer is read (for the log).
const maxRelayReply = 512

type httpRelay struct {
	url string
	hc  *http.Client
}

// NewHTTPRelay is the relay at base (the address without /v1/push; a
// trailing slash does not matter), spoken to over hc (nil: a client that
// gives up after 15 seconds).
func NewHTTPRelay(base string, hc *http.Client) Relay {
	if hc == nil {
		hc = &http.Client{Timeout: relayTimeout}
	}
	return &httpRelay{url: strings.TrimRight(base, "/") + "/v1/push", hc: hc}
}

func (r *httpRelay) Send(ctx context.Context, m RelayMsg) error {
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPushRejected, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		// an address that is no address will not mend by waiting, but it
		// may be mended by whoever set it: the event is kept a while
		return fmt.Errorf("%w: %w", ErrPushRetry, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Antresol/"+version.Version)
	resp, err := r.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", ErrPushRetry, err)
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, maxRelayReply))
	switch {
	case resp.StatusCode/100 == 2:
		return nil
	case resp.StatusCode == http.StatusGone:
		return fmt.Errorf("%w: %s", ErrPushGone, relayDetail(resp.StatusCode, reply))
	case resp.StatusCode == http.StatusBadRequest:
		return fmt.Errorf("%w: %s", ErrPushRejected, relayDetail(resp.StatusCode, reply))
	}
	// 429 and 5xx by the contract; anything else is a relay that is not as
	// it should be (a wrong address, a proxy in front), which may be mended
	return fmt.Errorf("%w: %s", ErrPushRetry, relayDetail(resp.StatusCode, reply))
}

func relayDetail(status int, reply []byte) string {
	s := "status " + strconv.Itoa(status)
	if t := strings.TrimSpace(string(reply)); t != "" {
		s += ": " + t
	}
	return s
}

// RelayFromEnv is the relay the environment names (PushRelayEnv, else
// DefaultPushRelay), or nil when push is off: no address, "off", or one
// that is not an http(s) address (said in the log).
func RelayFromEnv() Relay {
	return relayFor(os.Getenv(PushRelayEnv), DefaultPushRelay, slog.Default().With("component", "notify"))
}

func relayFor(setting, def string, log *slog.Logger) Relay {
	addr := strings.TrimSpace(setting)
	if addr == "" {
		addr = strings.TrimSpace(def)
	}
	if addr == "" || strings.EqualFold(addr, "off") {
		return nil
	}
	if u, err := url.Parse(addr); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		log.Warn("notify: the push relay address is not an http(s) address, push is off", "setting", PushRelayEnv)
		return nil
	}
	return NewHTTPRelay(addr, nil)
}

const (
	// pushGiveUp is how long after its first failure an event is still
	// tried; then it is let go, unsent.
	pushGiveUp = 6 * time.Hour
	// pushBackoffMax is the longest wait between two tries.
	pushBackoffMax = time.Hour
	// pushBackoffShift bounds the doubling: 2^6 minutes is already past
	// pushBackoffMax, and the shift cannot overflow however many failures.
	pushBackoffShift = 6
)

// pushFailed is what to do with the events ids after the relay did not take
// them (err, as Send gives it).
//
// ErrPushRejected ends them at once: marked done, said in the log. ErrPushGone
// is the caller's to deal with (it drops the device, DropPushToken), and the
// events are left. Any other error is a failure to try again: the failure is
// counted, push_next_at set to the wait after it (2^tries minutes, at most an
// hour), and the first failure's time kept; once six hours have passed since
// that first failure the event is marked done without being sent. Only the
// relay's failures count: the wait for quiet hours or the hourly ceiling
// before the first try is not a try, so an event that waited all night still
// has its six hours. An event already done is not touched.
func (s *Service) pushFailed(ctx context.Context, ids []int64, err error) error {
	if len(ids) == 0 {
		return nil
	}
	switch {
	case errors.Is(err, ErrPushGone):
		return nil
	case errors.Is(err, ErrPushRejected):
		n, uerr := s.pushDoneNow(ctx, ids)
		if n > 0 {
			s.log().Warn("notify: the push relay refused a message, dropped", "events", n, "err", err)
		}
		return uerr
	}
	dropped := 0
	for chunk := range slices.Chunk(ids, 500) {
		n, uerr := s.pushRetryLater(ctx, chunk)
		dropped += n
		if uerr != nil {
			return uerr
		}
	}
	if dropped > 0 {
		s.log().Warn("notify: push not delivered in six hours, dropped", "events", dropped, "err", err)
	}
	return nil
}

// pushRetryLater counts a failure for the events ids and sets their next
// try, or lets go of those whose first failure is six hours old; it says
// how many it let go.
func (s *Service) pushRetryLater(ctx context.Context, ids []int64) (dropped int, err error) {
	now := strconv.FormatInt(s.now().Unix(), 10)
	cutoff := strconv.FormatInt(s.now().Add(-pushGiveUp).Unix(), 10)
	// the wait after the failure being counted (tries+1): 2^that minutes,
	// at most pushBackoffMax
	wait := fmt.Sprintf(`min(1 << min(push_tries + 1, %d), %d) * 60`, pushBackoffShift, int(pushBackoffMax/time.Minute))
	in, args := db.InList(ids)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE notify_events SET push_sent_at=`+now+`, push_tries=push_tries+1
		WHERE push_sent_at IS NULL AND push_first_try_at IS NOT NULL AND push_first_try_at<=`+cutoff+` AND id IN `+in, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `UPDATE notify_events SET push_tries=push_tries+1,
		push_first_try_at=COALESCE(push_first_try_at, `+now+`), push_next_at=`+now+`+`+wait+`
		WHERE push_sent_at IS NULL AND id IN `+in, args...); err != nil {
		return 0, err
	}
	return int(n), tx.Commit()
}

// pushDoneNow marks the events ids that still wait for push as done, sent
// or not, and says how many it was.
func (s *Service) pushDoneNow(ctx context.Context, ids []int64) (int, error) {
	total := 0
	for chunk := range slices.Chunk(ids, 500) {
		in, args := db.InList(chunk)
		res, err := s.DB.ExecContext(ctx, `UPDATE notify_events SET push_sent_at=`+strconv.FormatInt(s.now().Unix(), 10)+
			` WHERE push_sent_at IS NULL AND id IN `+in, args...)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += int(n)
	}
	return total, nil
}
