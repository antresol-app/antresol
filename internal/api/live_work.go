package api

import (
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
)

// LiveWork remembers, in memory, the work for people that no manager of its
// own keeps a list of, for «Задачи → Сейчас»: the direct plays (a file read
// as it is), where each profile is in what it watches (its progress
// reports), who asked for each device copy, and the downloads under way. It
// is fed by the handlers as requests come and keeps nothing for long: no
// goroutine of its own, the old entries go on the next read. The zero value
// works; a nil one records nothing.
type LiveWork struct {
	Now func() time.Time

	mu        sync.Mutex
	plays     map[playKey]*directPlay
	pos       map[playKey]playPos // by profile and item
	copies    map[string]asker    // by device copy id
	transfers map[int64]*Transfer
	seq       int64
	pruned    time.Time // the last sweep of the stale entries (pruneLocked)
}

// playKey is a profile's play of one file (directPlay) or one item (playPos).
type playKey struct{ uid, id int64 }

// directPlay is a file a profile plays as it is.
type directPlay struct {
	item    int64
	device  string
	started time.Time
	seen    time.Time // the last read of the file or progress report
}

// playPos is where a profile is in an item, as its player last said.
type playPos struct {
	posMs, durMs int64
	at           time.Time
}

// asker is the profile and the device that asked for a device copy.
type asker struct {
	uid    int64
	device string
	at     time.Time
}

const (
	// playSeenFor: a direct play counts as going on while its file was read
	// or its progress reported this recently (players report every ~10 s).
	playSeenFor = 90 * time.Second
	// posFreshFor: how long a progress report says where the viewer is.
	posFreshFor = 2 * time.Minute
	// askerKeep: who asked for a device copy is kept this long (a copy waits
	// in its queue, then runs, within it).
	askerKeep = 24 * time.Hour
	// transferShowAfter: a download is listed once it has run this long (a
	// player's short range reads are not downloads).
	transferShowAfter = 2 * time.Second
	// pruneEvery: how often a write sweeps the stale entries, so that the
	// maps stay small on a server whose «Задачи» nobody opens.
	pruneEvery = time.Minute
)

func (l *LiveWork) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// DirectPlay records that profile uid plays file fileID (of item itemID) as
// it is on device.
func (l *LiveWork) DirectPlay(uid, fileID, itemID int64, device string) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now, false)
	if l.plays == nil {
		l.plays = map[playKey]*directPlay{}
	}
	l.plays[playKey{uid, fileID}] = &directPlay{item: itemID, device: device, started: now, seen: now}
}

// StopDirect forgets profile uid's direct play of fileID (it now plays
// through a session, or stopped).
func (l *LiveWork) StopDirect(uid, fileID int64) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.plays, playKey{uid, fileID})
}

// Streamed records a read of file fileID by profile uid: its direct play,
// if any, goes on.
func (l *LiveWork) Streamed(uid, fileID int64) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if p := l.plays[playKey{uid, fileID}]; p != nil {
		p.seen = now
	}
}

// Progress records where profile uid is in item itemID: a progress report
// of its player. Its direct play of the item, if any, goes on.
func (l *LiveWork) Progress(uid, itemID, posMs, durMs int64) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now, false)
	if l.pos == nil {
		l.pos = map[playKey]playPos{}
	}
	l.pos[playKey{uid, itemID}] = playPos{posMs: posMs, durMs: durMs, at: now}
	for k, p := range l.plays {
		if k.uid == uid && p.item == itemID {
			p.seen = now
		}
	}
}

// Position is where profile uid is in itemID, by a report within
// posFreshFor (ok false: none).
func (l *LiveWork) Position(uid, itemID int64) (posMs, durMs int64, ok bool) {
	if l == nil {
		return 0, 0, false
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	p, found := l.pos[playKey{uid, itemID}]
	if !found || now.Sub(p.at) > posFreshFor {
		return 0, 0, false
	}
	return p.posMs, p.durMs, true
}

// DirectInfo is a direct play going on.
type DirectInfo struct {
	UserID, FileID, ItemID int64
	Device                 string
	StartedAt              time.Time
}

// Directs lists the direct plays going on, the oldest first; the ones
// nobody read or reported within playSeenFor are forgotten, as are stale
// positions and askers.
func (l *LiveWork) Directs() []DirectInfo {
	if l == nil {
		return nil
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now, true)
	out := make([]DirectInfo, 0, len(l.plays))
	for k, p := range l.plays {
		out = append(out, DirectInfo{UserID: k.uid, FileID: k.id, ItemID: p.item, Device: p.device, StartedAt: p.started})
	}
	slices.SortFunc(out, func(a, b DirectInfo) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		if a.UserID != b.UserID {
			return int(a.UserID - b.UserID)
		}
		return int(a.FileID - b.FileID)
	})
	return out
}

// pruneLocked forgets the direct plays nobody read or reported within
// playSeenFor, the stale positions and askers: on every read (always), and
// on a write at most once in pruneEvery. l.mu is held.
func (l *LiveWork) pruneLocked(now time.Time, always bool) {
	if !always && now.Sub(l.pruned) < pruneEvery {
		return
	}
	l.pruned = now
	maps.DeleteFunc(l.plays, func(_ playKey, p *directPlay) bool { return now.Sub(p.seen) > playSeenFor })
	maps.DeleteFunc(l.pos, func(_ playKey, p playPos) bool { return now.Sub(p.at) > posFreshFor })
	maps.DeleteFunc(l.copies, func(_ string, a asker) bool { return now.Sub(a.at) > askerKeep })
}

// CopyAsked records who asked for device copy id.
func (l *LiveWork) CopyAsked(id string, uid int64, device string) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now, false)
	if l.copies == nil {
		l.copies = map[string]asker{}
	}
	l.copies[id] = asker{uid: uid, device: device, at: now}
}

// CopyAsker is the device that asked for copy id last ("" unknown).
func (l *LiveWork) CopyAsker(id string) (device string, ok bool) {
	if l == nil {
		return "", false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	a, ok := l.copies[id]
	return a.device, ok
}

// Transfer is one download under way: a file sent to a device. Count the
// bytes written with Add; End when the response is done.
type Transfer struct {
	l       *LiveWork
	id      int64
	UserID  int64
	FileID  int64
	CopyID  string // a device copy's id ("" the original file)
	Device  string
	Total   int64 // the whole file's size
	Offset  int64 // where the range sent starts
	Started time.Time
	sent    atomic.Int64
}

// Add counts n more bytes sent.
func (t *Transfer) Add(n int) {
	if t != nil {
		t.sent.Add(int64(n))
	}
}

// Sent is how many bytes this response has sent.
func (t *Transfer) Sent() int64 { return t.sent.Load() }

// End takes the transfer off the list.
func (t *Transfer) End() {
	if t == nil || t.l == nil {
		return
	}
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	delete(t.l.transfers, t.id)
}

// BeginTransfer lists a download of fileID (copyID: of that device copy) by
// profile uid on device, total bytes, sent from offset (a Range request).
func (l *LiveWork) BeginTransfer(uid, fileID int64, copyID, device string, total, offset int64) *Transfer {
	if l == nil {
		return nil
	}
	t := &Transfer{l: l, UserID: uid, FileID: fileID, CopyID: copyID, Device: device, Total: total, Offset: offset, Started: l.now()}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.transfers == nil {
		l.transfers = map[int64]*Transfer{}
	}
	l.seq++
	t.id = l.seq
	l.transfers[t.id] = t
	return t
}

// TransferInfo is a download under way as «Сейчас» lists it.
type TransferInfo struct {
	ID             int64
	UserID, FileID int64
	CopyID, Device string
	Done, Total    int64
	BytesPerSec    int64
	StartedAt      time.Time
	EtaSec         int
}

// Transfers lists the downloads that have run transferShowAfter, the oldest
// first.
func (l *LiveWork) Transfers() []TransferInfo {
	if l == nil {
		return nil
	}
	now := l.now()
	l.mu.Lock()
	list := slices.Collect(maps.Values(l.transfers))
	l.mu.Unlock()
	var out []TransferInfo
	for _, t := range list {
		el := now.Sub(t.Started)
		if el < transferShowAfter {
			continue
		}
		sent := t.Sent()
		in := TransferInfo{ID: t.id, UserID: t.UserID, FileID: t.FileID, CopyID: t.CopyID, Device: t.Device,
			Done: min(t.Offset+sent, t.Total), Total: t.Total, StartedAt: t.Started}
		if s := el.Seconds(); s > 0 {
			in.BytesPerSec = int64(float64(sent) / s)
		}
		if in.BytesPerSec > 0 && in.Total > in.Done {
			in.EtaSec = int((in.Total - in.Done) / in.BytesPerSec)
		}
		out = append(out, in)
	}
	slices.SortFunc(out, func(a, b TransferInfo) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return int(a.ID - b.ID)
	})
	return out
}

// countingWriter counts what a response writes into its Transfer.
type countingWriter struct {
	http.ResponseWriter
	t *Transfer
}

func (c countingWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.t.Add(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the connection.
func (c countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// transferChunk is how much of a download goes to the connection between
// two counts: small enough for «Сейчас» to see the bytes move, large enough
// to cost nothing.
const transferChunk = 4 << 20

// onlyWriter hides a writer's ReadFrom (io.Copy would call it back).
type onlyWriter struct{ io.Writer }

// ReadFrom keeps net/http's sendfile for the file a download sends (a
// writer without it makes io.Copy read and write the whole file through a
// 32 KB buffer): the body goes to the connection's own ReadFrom a chunk at
// a time, each counted once it is out. src is what http.ServeContent
// copies: the file, under the range's io.LimitedReader.
func (c countingWriter) ReadFrom(src io.Reader) (int64, error) {
	rf, ok := c.ResponseWriter.(io.ReaderFrom)
	if !ok {
		return io.Copy(onlyWriter{c}, src)
	}
	r, lr, left := src, (*io.LimitedReader)(nil), int64(-1)
	if l, ok := src.(*io.LimitedReader); ok {
		// one LimitedReader over the file, as sendfile takes it, not two
		r, lr, left = l.R, l, l.N
	}
	var total int64
	for left != 0 {
		n := int64(transferChunk)
		if left > 0 {
			n = min(n, left)
		}
		k, err := rf.ReadFrom(&io.LimitedReader{R: r, N: n})
		total += k
		c.t.Add(int(k))
		if lr != nil {
			lr.N -= k
		}
		if left > 0 {
			left -= k
		}
		if err != nil || k < n {
			return total, err // an error, or the end of the file
		}
	}
	return total, nil
}

// rangeStart is where a "bytes=N-…" Range header starts (0: none, or
// another form).
func rangeStart(h string) int64 {
	spec, ok := strings.CutPrefix(h, "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return 0
	}
	from, _, _ := strings.Cut(spec, "-")
	n, err := strconv.ParseInt(strings.TrimSpace(from), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// trackTransfer lists a GET of a whole-file download (size bytes) while it
// is sent, and returns the writer that counts it and the end to defer. A
// HEAD, or no LiveWork, is not tracked.
func (l *LiveWork) trackTransfer(w http.ResponseWriter, r *http.Request, fileID int64, copyID string, size int64) (http.ResponseWriter, func()) {
	if l == nil || r.Method != http.MethodGet {
		return w, func() {}
	}
	t := l.BeginTransfer(userOf(r).ID, fileID, copyID, deviceOf(r), size, rangeStart(r.Header.Get("Range")))
	return countingWriter{ResponseWriter: w, t: t}, t.End
}

// deviceOf names the device of a request: a native app's own name for its
// device (else its model), a browser's name and system («Safari, Mac»); ""
// when nothing is known.
func deviceOf(r *http.Request) string {
	if s, ok := auth.SessionFrom(r.Context()); ok && s.Kind == auth.KindNative {
		if n := strings.TrimSpace(s.Device.Name); n != "" {
			return n
		}
		if m := strings.TrimSpace(s.Device.Model); m != "" {
			return m
		}
	}
	b, sys := browserOf(r.UserAgent())
	switch {
	case b != "" && sys != "":
		return b + ", " + sys
	case b != "":
		return b
	}
	return sys
}
