package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/fsutil"
)

const segmentSeconds = 6

var (
	segmentName = regexp.MustCompile(`^(seg(\d{5,9})\.(ts|m4s)|init\.mp4)$`)
	// sessionDir is the name of a session directory (Start makes 8 random bytes in hex).
	sessionDir = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

var (
	ErrNoSession = errors.New("media: hls session not found")
	ErrNoSegment = errors.New("media: segment not found")
	// ErrSegmentGone: the segment lay too far behind the player and was deleted.
	ErrSegmentGone = errors.New("media: segment was trimmed")
	// ErrNotReady: ffmpeg is still working on the first segment.
	ErrNotReady = errors.New("media: hls playlist not ready yet")
	// ErrUserLimit: the profile already has UserLimit sessions.
	ErrUserLimit = errors.New("media: too many hls sessions for this profile")
	// ErrBusy: the server already runs GlobalLimit sessions.
	ErrBusy = errors.New("media: too many hls sessions")
	// ErrNoSpace: the transcode dir has less than MinFreeBytes free.
	ErrNoSpace = errors.New("media: not enough free space for transcoding")
)

// HLSManager runs ffmpeg HLS sessions in WorkDir (one sub-directory each).
//
// The disk use is bounded: ffmpeg reads at ReadRate× real time after a
// ReadBurst-second burst, is paused (SIGSTOP) once it is AheadSegments
// ahead of the last segment the player asked for and resumed when the
// player gets within half of that; segments more than KeepBehind behind
// the player are deleted; when all sessions together hold more than
// MaxBytes, the sessions nobody has watched for EvictIdle are stopped,
// oldest first. At most UserLimit sessions per profile and GlobalLimit in
// total run at once, and none starts while the disk has less than
// MinFreeBytes free. Stale session dirs (a crash, a SIGKILL) are removed
// when the manager starts.
//
// Zero values pick defaults (IdleTimeout 120s, SweepInterval 3s,
// PlaylistWait 15s, SegmentWait 20s, UserLimit 2, GlobalLimit 4, MaxBytes 20 GiB,
// AheadSegments 50, KeepBehind 100, ReadRate 2, ReadBurst 30s,
// MinFreeBytes 2 GiB, EvictIdle 2m, Now = time.Now); a negative value
// turns that limit off. Call Close when done: it kills every ffmpeg.
type HLSManager struct {
	FFmpeg  string
	WorkDir string
	HW      string // "qsv" | "vaapi" | "nvenc" | "videotoolbox" | "none"
	// Accel, when set, replaces HW: the hardware settings in effect when a
	// session starts (mode, HDR tone mapping, HEVC output).
	Accel *Accel

	IdleTimeout   time.Duration
	SweepInterval time.Duration
	PlaylistWait  time.Duration
	// SegmentWait bounds how long a segment request of a complete-playlist
	// session waits for ffmpeg to write that segment (hls_complete.go).
	SegmentWait time.Duration
	// IndexDir caches the keyframe indexes of remuxed files (default
	// WorkDir/keyindex; Start's stale-dir sweep leaves it alone).
	IndexDir string
	Now      func() time.Time

	UserLimit, GlobalLimit int
	MaxBytes               int64
	AheadSegments          int
	KeepBehind             int
	ReadRate, ReadBurst    float64
	MinFreeBytes           int64
	EvictIdle              time.Duration

	once     sync.Once
	root     context.Context // lifetime of all ffmpeg processes; cancelled by Close
	rootStop context.CancelFunc
	mu       sync.Mutex
	sessions map[string]*session
	closed   bool
}

// StartOptions describe a new session.
type StartOptions struct {
	UserID int64 // the profile; counts against UserLimit
	FileID int64
	// Input is a local file or a loopback http URL (the local stream);
	// other URLs are ErrUnsafeInput.
	Input    string
	Decision Decision
	// AudioIndex overrides Decision.AudioIndex when >= 0.
	AudioIndex int
	StartSec   float64
	// DurationSec is the source's duration (0 = unknown). With it a
	// transcoded session also has a complete VOD playlist (CompletePlaylist).
	DurationSec float64
	// StreamStart is where the stream starts on the file's timeline (a
	// copied video: the keyframe before StartSec; default StartSec).
	StreamStart float64
	// Replace is the profile's previous session (a seek or track change):
	// it is stopped first, so a reload never hits the limit.
	Replace string
	// Device names the device that plays it («iPhone Анны», «Safari, Mac»;
	// "": unknown), for the admin's «Задачи → Сейчас».
	Device string
}

// SessionStatus is what the player's heartbeat learns about its session.
type SessionStatus struct {
	Segments int  `json:"segments"` // segments written so far
	Running  bool `json:"running"`  // ffmpeg has not finished
	Paused   bool `json:"paused"`   // ffmpeg waits: it is far ahead of the player
}

type session struct {
	// launchedAt: when the running ffmpeg started (IOBusy)
	launchedAt time.Time
	id         string
	uid        int64
	fileID     int64
	device     string
	created    time.Time
	dir        string
	input      string
	d          Decision
	startSec   float64
	// guarded by HLSManager.mu
	hw       string
	retried  bool
	cancel   context.CancelFunc
	cmd      *exec.Cmd
	done     chan struct{}
	stderr   *tailBuf
	last     time.Time // any request, heartbeats included (idle timeout)
	lastData time.Time // last playlist/segment request (byte budget)
	lastSeg  time.Time // last segment served (Reading)
	reqSeg   int       // last served segment index (a restart before it moves it back), -1 = none yet
	paused   bool
	segs     int   // highest segment index written + 1
	bytes    int64 // size of the dir at the last sweep
	trimmed  int   // segments below this index were deleted
	// complete: the seconds the complete VOD playlist covers, 0 = none
	complete float64
	// firstSeg: the segment the running ffmpeg started at (a far request
	// restarts it there, on the same 6 s grid; hls_complete.go)
	firstSeg int
	// earlier: segments listed by earlier ffmpeg runs of this session
	earlier map[string]bool
	// restarting: a far request is moving ffmpeg (others just wait)
	restarting bool
	// waitingFor: the segments of a transcode's complete playlist that
	// requests wait for, and how many (ffmpeg is not paused meanwhile, a
	// restart serves them too; a remux keeps its own: remuxState)
	waitingFor map[int]int
	// drifted: the once-per-session log of a segment off the listed length
	drifted bool
	// remux: a copied video's complete playlist from its keyframe index
	// (hls_remux.go); nil = the EVENT playlist
	remux *remuxState
	// webMu: one web.m3u8 rewrite at a time (an older copy never replaces a newer one)
	webMu sync.Mutex
	// listedAt: when a growing playlist was first answered (PlaylistAhead)
	listedAt time.Time
}

func (m *HLSManager) init() {
	m.once.Do(func() {
		def := func(v *int, d int) {
			if *v == 0 {
				*v = d
			}
		}
		if m.IdleTimeout == 0 {
			m.IdleTimeout = 120 * time.Second
		}
		if m.SweepInterval == 0 {
			// each sweep lists and stats every file of every session dir
			// (up to ~150 per session); the limits it enforces move slowly
			m.SweepInterval = 3 * time.Second
		}
		if m.PlaylistWait == 0 {
			m.PlaylistWait = 15 * time.Second
		}
		if m.SegmentWait == 0 {
			m.SegmentWait = 20 * time.Second
		}
		if m.IndexDir == "" {
			m.IndexDir = filepath.Join(m.WorkDir, "keyindex")
		}
		if m.Now == nil {
			m.Now = time.Now
		}
		def(&m.UserLimit, 2)
		def(&m.GlobalLimit, 4)
		def(&m.AheadSegments, 50)
		def(&m.KeepBehind, 100)
		if m.MaxBytes == 0 {
			m.MaxBytes = 20 << 30
		}
		if m.ReadRate == 0 {
			m.ReadRate = 2
		}
		if m.ReadBurst == 0 {
			m.ReadBurst = 30
		}
		if m.MinFreeBytes == 0 {
			m.MinFreeBytes = 2 << 30
		}
		if m.EvictIdle == 0 {
			m.EvictIdle = 2 * time.Minute
		}
		m.sessions = map[string]*session{}
		m.root, m.rootStop = context.WithCancel(context.Background())
		m.wipeStale()
		go m.sweepLoop()
	})
}

// wipeStale removes session dirs left by an earlier process. Only names
// that Start creates are touched: a WorkDir pointed at the wrong place
// loses nothing else.
func (m *HLSManager) wipeStale() {
	es, err := os.ReadDir(m.WorkDir)
	if err != nil {
		return
	}
	for _, e := range es {
		if e.IsDir() && sessionDir.MatchString(e.Name()) {
			if err := os.RemoveAll(filepath.Join(m.WorkDir, e.Name())); err != nil {
				log.Printf("media: remove stale hls dir %s: %v", e.Name(), err)
			}
		}
	}
}

func (m *HLSManager) sweepLoop() {
	t := time.NewTicker(m.SweepInterval)
	defer t.Stop()
	for {
		select {
		case <-m.root.Done():
			return
		case <-t.C:
			now := m.Now()
			var idle []string
			m.mu.Lock()
			for id, s := range m.sessions {
				if now.Sub(s.last) > m.IdleTimeout {
					idle = append(idle, id)
				}
			}
			m.mu.Unlock()
			for _, id := range idle {
				m.Stop(id)
			}
			m.throttle(now)
		}
	}
}

// ioBusyWindow: how long after an ffmpeg start (a play or a seek: the
// player waits for its first segments, read at full speed) IOBusy holds.
const ioBusyWindow = 20 * time.Second

// IOBusy reports a session whose ffmpeg started within ioBusyWindow:
// background reads of the media disk (subtitle extraction) should wait
// meanwhile. On the server's spinning disk a full-file read next to a
// seek made the first segment take 2-9 s instead of 0.1 s.
func (m *HLSManager) IOBusy() bool {
	m.init()
	now := m.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if !s.launchedAt.IsZero() && now.Sub(s.launchedAt) < ioBusyWindow && !isDone(s.done) {
			return true
		}
	}
	return false
}

// Reading reports an HLS session reading the media disk: its ffmpeg runs
// (not held paused far ahead of the player) or it served a segment within
// d. A live but idle session (a paused player's heartbeats) is not: the
// skip-segment analysis may read meanwhile.
func (m *HLSManager) Reading(d time.Duration) bool {
	m.init()
	now := m.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if (s.done != nil && !isDone(s.done) && !s.paused) || (!s.lastSeg.IsZero() && now.Sub(s.lastSeg) < d) {
			return true
		}
	}
	return false
}

func (m *HLSManager) throttleArgs() Throttle {
	if m.ReadRate <= 0 {
		return Throttle{}
	}
	return Throttle{Rate: m.ReadRate, Burst: max(m.ReadBurst, 0)}
}

// launchLocked starts (or restarts) ffmpeg for s with the given hw mode.
// m.mu must be held.
func (m *HLSManager) launchLocked(s *session, hw string) error {
	sctx, cancel := context.WithCancel(m.root)
	args := BuildArgsThrottled(hw, s.input, s.d, s.startSec+float64(s.firstSeg*segmentSeconds), s.dir, m.throttleArgs())
	if s.firstSeg > 0 {
		args = fromSegment(args, s.firstSeg)
	}
	if s.remux != nil {
		ss := s.remux.remuxStart()
		th := m.throttleArgs()
		th.Burst = s.remux.burst(th.Burst)
		args = remuxArgs(BuildArgsThrottled(hw, s.input, s.d, ss, s.dir, th), s.d, s.remux.run, ss-s.remux.streamAbs+s.remux.margin)
	}
	cmd := exec.CommandContext(sctx, m.FFmpeg, args...)
	cmd.WaitDelay = 2 * time.Second
	tail := &tailBuf{max: 4096}
	cmd.Stderr = tail
	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("ffmpeg: %w", err)
	}
	s.launchedAt = m.Now()
	done := make(chan struct{})
	s.hw, s.cancel, s.cmd, s.done, s.stderr = hw, cancel, cmd, done, tail
	s.paused, s.segs, s.trimmed = false, 0, 0
	go func() {
		cmd.Wait() // reaps the process; no zombies
		close(done)
	}()
	return nil
}

// Start launches ffmpeg for o.Input. ctx only bounds start-up; the process
// lives until Stop, idle timeout, eviction or Close, so a per-request ctx is
// fine.
func (m *HLSManager) Start(ctx context.Context, o StartOptions) (string, error) {
	m.init()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, _, err := InputArgs(o.Input); err != nil {
		return "", err
	}
	if o.Decision.AudioInput != "" && AudioInputArgs(o.Decision.AudioInput) == nil {
		return "", ErrUnsafeInput
	}
	d := o.Decision
	if o.AudioIndex >= 0 {
		d.AudioIndex = o.AudioIndex
	}
	// the hardware settings in effect now (a session keeps them)
	hw := m.HW
	if m.Accel != nil {
		hw = m.Accel.Mode()
		d = m.Accel.plan(hw, d)
	}
	if o.Replace != "" {
		m.mu.Lock()
		r := m.sessions[o.Replace]
		own := r != nil && r.uid == o.UserID
		m.mu.Unlock()
		if own {
			m.Stop(o.Replace)
		}
	}
	if o.FileID != 0 {
		// A reload or reopen of the same file by the same profile replaces
		// the orphan the old page left behind (it would idle out in 2 min).
		m.mu.Lock()
		var dup []string
		for id, x := range m.sessions {
			if x.uid == o.UserID && x.fileID == o.FileID {
				dup = append(dup, id)
			}
		}
		m.mu.Unlock()
		for _, id := range dup {
			m.Stop(id)
		}
	}
	if err := os.MkdirAll(m.WorkDir, 0o755); err != nil {
		return "", err
	}
	if m.MinFreeBytes > 0 {
		if free, err := freeBytes(m.WorkDir); err == nil && free < m.MinFreeBytes {
			return "", ErrNoSpace
		}
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	dir := filepath.Join(m.WorkDir, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	s := &session{id: id, uid: o.UserID, fileID: o.FileID, device: o.Device, dir: dir, input: o.Input, d: d, startSec: o.StartSec, reqSeg: -1,
		complete: completeTotal(d, o.Input, o.DurationSec, o.StartSec), remux: m.remuxFor(d, o)}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		os.RemoveAll(dir)
		return "", errors.New("media: hls manager closed")
	}
	mine := 0
	for _, x := range m.sessions {
		if x.uid == o.UserID {
			mine++
		}
	}
	var held int64
	for _, x := range m.sessions {
		held += x.bytes
	}
	switch {
	case m.MaxBytes > 0 && held >= m.MaxBytes:
		// Active sessions already fill the budget (eviction only takes idle
		// ones): do not add another that would push the disk further.
		os.RemoveAll(dir)
		return "", ErrNoSpace
	case m.UserLimit > 0 && mine >= m.UserLimit:
		os.RemoveAll(dir)
		return "", ErrUserLimit
	case m.GlobalLimit > 0 && len(m.sessions) >= m.GlobalLimit:
		os.RemoveAll(dir)
		return "", ErrBusy
	}
	if err := m.launchLocked(s, hw); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	s.last = m.Now()
	s.lastData, s.created = s.last, s.last
	m.sessions[id] = s
	return id, nil
}

// get returns the session and marks it used; data = a playlist or segment
// request (the player is watching), not just a heartbeat.
func (m *HLSManager) get(id string, data bool) (*session, error) {
	m.init()
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil {
		return nil, ErrNoSession
	}
	s.last = m.Now()
	if data {
		s.lastData = s.last
	}
	return s, nil
}

func isDone(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// Touch is the player's heartbeat: it keeps a paused player's session from
// the idle timeout and reports how the session is doing.
func (m *HLSManager) Touch(id string) (SessionStatus, error) {
	s, err := m.get(id, false)
	if err != nil {
		return SessionStatus{}, err
	}
	m.mu.Lock()
	remux := s.remux != nil
	m.mu.Unlock()
	var covered float64
	if remux {
		covered = m.coveredEnd(s) // a remux counts 6 s steps of what ffmpeg wrote
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	segs := s.segs
	if remux {
		segs = int(covered / segmentSeconds)
	}
	return SessionStatus{Segments: segs, Running: !isDone(s.done), Paused: s.paused}, nil
}

// Playlist returns the playlist path, waiting up to PlaylistWait for ffmpeg
// to list the first segment; still working by then is ErrNotReady (the
// player asks again). If a hardware-accelerated ffmpeg dies before that
// (e.g. the encoder fails to open), the session is restarted once in
// software mode.
func (m *HLSManager) Playlist(id string) (string, error) {
	s, err := m.get(id, true)
	if err != nil {
		return "", err
	}
	p := filepath.Join(s.dir, "index.m3u8")
	m.mu.Lock()
	lead := 0.0
	if s.remux != nil {
		lead = -s.remux.runStarts[0]
	}
	m.mu.Unlock()
	// Ready once ffmpeg listed a segment: an ffmpeg whose encoder fails to
	// open may already have written a bare playlist header.
	ready := func() bool { b, err := os.ReadFile(p); return err == nil && bytes.Contains(b, []byte("#EXTINF")) }
	if lead > 0 {
		// A remux's first run begins a keyframe before the stream start: the
		// player's clock is startSec + currentTime, so the playlist it gets
		// (the web, an app session without a complete one) leaves that GOP out.
		web := filepath.Join(s.dir, webPlaylist)
		p0 := p
		p = web
		ready = func() bool {
			s.webMu.Lock()
			defer s.webMu.Unlock()
			b, err := os.ReadFile(p0)
			if err != nil {
				return false
			}
			out, ok := dropLead(string(b), lead)
			if !ok {
				return false
			}
			return fsutil.WriteFileAtomic(web, []byte(out), 0o644) == nil
		}
	}
	deadline := time.NewTimer(m.PlaylistWait)
	defer deadline.Stop()
	for {
		m.mu.Lock()
		done := s.done
		m.mu.Unlock()
		select {
		case <-done:
			if ready() {
				return p, nil
			}
			m.mu.Lock()
			if m.sessions[id] != s {
				m.mu.Unlock()
				return "", ErrNoSession
			}
			if s.done != done { // someone else already restarted it
				m.mu.Unlock()
				continue
			}
			if s.hw == "none" || s.hw == "" || s.d.VideoCopy || s.retried {
				msg := s.stderr.String()
				m.mu.Unlock()
				return "", fmt.Errorf("media: ffmpeg exited without a playlist: %s", logInput(msg))
			}
			// the GPU's tone mapping refused the picture (tonemap_vaapi
			// takes only HDR10 with mastering metadata): the same GPU with
			// the CPU's tone mapping first, then software
			hw, why := "none", "in software"
			if s.d.Tonemap == "gpu" || s.d.Tonemap == TonemapVulkan {
				s.d.Tonemap = ""
				if m.Accel.Tonemap(HWNone, s.d.HDRTransfer, false, false) == "cpu" {
					s.d.Tonemap = "cpu"
				}
				hw, why = s.hw, "with the CPU's tone mapping"
			} else {
				s.retried = true
				// software encodes H.264 (fMP4 segments stay)
				s.d.OutHEVC = false
			}
			log.Printf("media: hls %s: %s ffmpeg exited before the first segment, retrying %s: %s",
				id, s.hw, why, logInput(s.stderr.String()))
			cleanDir(s.dir)
			err := m.launchLocked(s, hw)
			m.mu.Unlock()
			if err != nil {
				return "", err
			}
			continue
		case <-deadline.C:
			if ready() {
				return p, nil
			}
			return "", ErrNotReady
		case <-time.After(50 * time.Millisecond):
			if ready() {
				return p, nil
			}
		}
	}
}

// listAhead: how long the first answer of a growing playlist may wait for
// more segments once the first one is listed.
const listAhead = 1500 * time.Millisecond

// PlaylistAhead is Playlist for a player that reads ffmpeg's growing
// playlist: its first answer lists enough to play on until the player asks
// again. hls.js comes back a whole target duration later, so a list of one
// segment (10 s in a film with a keyframe every 10 s) ran dry by then, and
// at once when the viewer started in the middle of it, with the segments
// after it long on disk. A source too slow to fill the list in listAhead
// gets what there is.
func (m *HLSManager) PlaylistAhead(ctx context.Context, id string) (string, error) {
	p, err := m.Playlist(id)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	s := m.sessions[id]
	var until time.Time
	if s != nil {
		if s.listedAt.IsZero() {
			s.listedAt = time.Now()
		}
		until = s.listedAt.Add(listAhead)
	}
	m.mu.Unlock()
	for time.Now().Before(until) {
		if b, err := os.ReadFile(p); err != nil || listsEnough(string(b)) {
			break
		}
		select {
		case <-ctx.Done():
			return p, nil
		case <-time.After(50 * time.Millisecond):
		}
		if p, err = m.Playlist(id); err != nil {
			return "", err
		}
	}
	return p, nil
}

// listsEnough: the playlist is whole, or reaches past the player's next
// request for it wherever in the first segment it starts (two target
// durations and a little to load in).
func listsEnough(playlist string) bool {
	if strings.Contains(playlist, "#EXT-X-ENDLIST") {
		return true
	}
	var target, listed float64
	for line := range strings.Lines(playlist) {
		if v, ok := strings.CutPrefix(line, "#EXT-X-TARGETDURATION:"); ok {
			target, _ = strconv.ParseFloat(strings.TrimSpace(v), 64)
		} else if v, ok := strings.CutPrefix(line, "#EXTINF:"); ok {
			d, _ := strconv.ParseFloat(strings.SplitN(strings.TrimSpace(v), ",", 2)[0], 64)
			listed += d
		}
	}
	return listed >= 2*target+2
}

// webPlaylist is the EVENT playlist without a remux's lead GOP (Playlist).
const webPlaylist = "web.m3u8"

// dropLead leaves out the first run's GOPs that end before the stream
// start, lead seconds after the run's start (a GOP mostly before it goes).
// false: nothing after them is listed yet.
func dropLead(playlist string, lead float64) (string, bool) {
	lines := strings.SplitAfter(playlist, "\n")
	var b strings.Builder
	t, dropped, trimming, listed := -lead, 0, true, false
	for i := 0; i < len(lines); i++ {
		body := strings.TrimSpace(lines[i])
		if v, ok := strings.CutPrefix(body, "#EXTINF:"); ok && i+1 < len(lines) {
			d, _ := strconv.ParseFloat(strings.SplitN(v, ",", 2)[0], 64)
			n, isSeg := segIndex(strings.TrimSpace(lines[i+1]))
			if trimming && isSeg && n < runSpan && t+d/2 < 0 {
				t += d
				dropped++
				i++ // its URI
				continue
			}
			trimming, listed = false, true
		}
		b.WriteString(lines[i])
	}
	out := b.String()
	if dropped > 0 {
		out = mediaSequence.ReplaceAllStringFunc(out, func(m string) string {
			n, _ := strconv.Atoi(m[len("#EXT-X-MEDIA-SEQUENCE:"):])
			return "#EXT-X-MEDIA-SEQUENCE:" + strconv.Itoa(n+dropped)
		})
	}
	return out, listed || strings.Contains(out, "#EXT-X-ENDLIST")
}

var mediaSequence = regexp.MustCompile(`#EXT-X-MEDIA-SEQUENCE:\d+`)

func cleanDir(dir string) {
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		os.Remove(filepath.Join(dir, e.Name()))
	}
}

// segIndex is the number of a segment file name (seg00042.ts → 42).
func segIndex(name string) (int, bool) {
	m := segmentName.FindStringSubmatch(name)
	if m == nil || m[2] == "" {
		return 0, false
	}
	n, err := strconv.Atoi(m[2])
	return n, err == nil
}

// Segment returns the path of a segment (or init.mp4) of the session. A
// request moves the player's position: ffmpeg resumes when it is no longer
// far ahead. ctx is the request's: once its client has gone it waits no
// longer and does not move ffmpeg. complete: the player was given the
// session's complete playlist (CompletePlaylist), so a segment deleted far
// behind it is made again; a player of ffmpeg's own playlist gets
// ErrSegmentGone (a restart would rewrite that playlist under it).
func (m *HLSManager) Segment(ctx context.Context, id, name string, complete bool) (string, error) {
	s, err := m.get(id, true)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	s.lastSeg = m.Now()
	m.mu.Unlock()
	if mm := vsegName.FindStringSubmatch(name); mm != nil {
		m.mu.Lock()
		remux := s.remux != nil
		m.mu.Unlock()
		if !remux {
			return "", ErrNoSegment
		}
		k, _ := strconv.Atoi(mm[1])
		return m.remuxSegment(ctx, s, k, name)
	}
	if !segmentName.MatchString(name) {
		return "", ErrNoSegment
	}
	if idx, ok := segIndex(name); ok {
		m.mu.Lock()
		if idx < s.trimmed && !(complete && s.complete > 0) {
			m.mu.Unlock()
			return "", ErrSegmentGone
		}
		if s.paused && s.segs-1-idx <= m.AheadSegments/2 {
			m.resumeLocked(s)
		}
		waits := s.complete > 0
		if waits {
			if s.waitingFor == nil {
				s.waitingFor = map[int]int{}
			}
			s.waitingFor[idx]++
		}
		m.mu.Unlock()
		if waits {
			defer func() {
				m.mu.Lock()
				if s.waitingFor[idx]--; s.waitingFor[idx] == 0 {
					delete(s.waitingFor, idx)
				}
				m.mu.Unlock()
			}()
			// the complete playlist lists segments ffmpeg has not written yet:
			// far away, ffmpeg moves there; near, the request waits for it
			again, err := m.restartIfFar(ctx, s, idx, name)
			if err != nil {
				return "", err
			}
			if err := m.awaitListed(ctx, s, idx, name, again); err != nil {
				return "", err
			}
			m.checkDrift(s, idx, name)
		}
	}
	p := filepath.Join(s.dir, name)
	if _, err := os.Stat(p); err != nil {
		return "", ErrNoSegment
	}
	if idx, ok := segIndex(name); ok {
		// only a served segment is the player's position (the sweep trims
		// behind it and pauses ffmpeg ahead of it)
		m.mu.Lock()
		s.reqSeg = idx
		m.mu.Unlock()
	}
	return p, nil
}

// Stop kills the session's ffmpeg, waits for it to exit and removes its files.
func (m *HLSManager) Stop(id string) { m.stopIf(id, func(*session) bool { return true }) }

// stopIdle is Stop for a session unwatched for more than EvictIdle at this
// moment; false: it is watched, or gone.
func (m *HLSManager) stopIdle(id string) bool {
	return m.stopIf(id, func(s *session) bool { return m.Now().Sub(s.lastData) > m.EvictIdle })
}

// stopIf is Stop when ok (called under the lock) says so of the session.
func (m *HLSManager) stopIf(id string, ok func(*session) bool) bool {
	m.init()
	m.mu.Lock()
	s := m.sessions[id]
	if s == nil || !ok(s) {
		m.mu.Unlock()
		return false
	}
	delete(m.sessions, id)
	s.cancel()
	m.mu.Unlock()
	reap([]*session{s}, 5*time.Second)
	return true
}

// reap waits (up to wait in total) for the killed sessions' ffmpeg to exit
// and removes their dirs.
func reap(list []*session, wait time.Duration) {
	dl := time.NewTimer(wait)
	defer dl.Stop()
	for _, s := range list {
		select {
		case <-s.done:
		case <-dl.C:
		}
	}
	for _, s := range list {
		if err := os.RemoveAll(s.dir); err != nil {
			log.Printf("media: remove hls dir %s: %v", s.id, err)
		}
	}
}

// Close kills every ffmpeg at once and stops the idle sweeper. It returns
// within a few seconds whatever the sessions do (shutdown has a budget).
func (m *HLSManager) Close() {
	m.init()
	m.mu.Lock()
	m.closed = true
	list := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.sessions = map[string]*session{}
	m.mu.Unlock()
	m.rootStop() // cancels every ffmpeg's context: SIGKILL, paused or not
	reap(list, 3*time.Second)
}

func isHTTP(in string) bool {
	return strings.HasPrefix(in, "http://") || strings.HasPrefix(in, "https://")
}

// Throttle limits how fast ffmpeg reads its input: Rate× real time after
// Burst seconds read at full speed. The zero value reads at full speed.
type Throttle struct{ Rate, Burst float64 }

// BuildArgsThrottled assembles the ffmpeg command line (without the binary
// name), its input read at th's rate. The audio track is d.AudioIndex (-1 =
// no audio), or the external file d.AudioInput (a second input seeked like
// the first).
func BuildArgsThrottled(hw, input string, d Decision, startSec float64, outDir string, th Throttle) []string {
	a := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
	transcode := !d.VideoCopy
	burn := transcode && d.BurnSub > 0
	// overlay and the CPU's tone mapping run on system frames: no GPU decode
	// (NVDEC hands back system frames anyway)
	swFrames := burn || d.Tonemap == "cpu" && hw != HWNVENC
	if transcode && !swFrames {
		if hw == HWQSV && qsvNeedsVAAPI(d.VideoCodec, d.SourcePixFmt, d.TargetHeight, d.SourceHeight, d.Tonemap) {
			a = append(a, qsvVAAPIDevices()...)
		}
		a = append(a, transcodeDecodeArgs(hw, d.VideoCodec, d.SourcePixFmt, d.Tonemap)...)
	} else if transcode {
		a = append(a, hwDeviceArgs(hw)...) // the encoder's device
	}
	if startSec > 0 {
		a = append(a, "-ss", strconv.FormatFloat(startSec, 'f', -1, 64))
	}
	opts, operand, err := InputArgs(input)
	if err != nil {
		// Start refuses such inputs; never hand ffmpeg a LAN URL anyway.
		opts, operand = []string{"-protocol_whitelist", "file"}, "file:/dev/null"
	}
	a = append(a, opts...)
	if th.Rate > 0 {
		a = append(a, "-readrate", strconv.FormatFloat(th.Rate, 'f', -1, 64),
			"-readrate_initial_burst", strconv.FormatFloat(th.Burst, 'f', -1, 64))
	}
	if isHTTP(operand) {
		a = append(a, httpReconnectArgs...)
	}
	a = append(a, "-i", operand)
	if d.AudioInput != "" {
		// an external audio file (extaudio): the same timeline, so the same
		// seek; a local file or a loopback http URL (AudioInputArgs)
		a = append(a, inputOffsetArgs(d.AudioInputOffsetMs)...)
		if startSec > 0 {
			// at a tempo the track runs faster or slower on its own time:
			// video time s is its time s·tempo (vofit's fit)
			ss := startSec
			if tempoOn(d.AudioInputTempo) {
				ss = math.Round(startSec*d.AudioInputTempo*1000) / 1000
			}
			// a raw stream over http starts at the byte offset of ss
			// instead (its timeline then begins at 0, like the seeked video's)
			if seek, ok := byteSeekArgs(d.AudioInput, d.AudioInputByteSeek, ss); ok {
				a = append(a, seek...)
			} else {
				a = append(a, "-ss", strconv.FormatFloat(ss, 'f', -1, 64))
			}
		}
		a = append(a, audioInputArgsOrNull(d.AudioInput)...)
	}
	boost := d.Dialogue != nil && d.AudioIndex >= 0
	if boost {
		track := "0:" + strconv.Itoa(d.AudioIndex)
		if d.AudioInput != "" {
			track = "1:a:0"
		}
		a = append(a, "-filter_complex", d.Dialogue.graph(track, d.AudioInputTempo))
	}
	if !burn {
		a = append(a, "-map", "0:v:0?")
	}
	if boost {
		a = append(a, "-map", "[dlg]")
	} else if d.AudioInput != "" && d.AudioIndex >= 0 {
		a = append(a, "-map", "1:a:0")
	} else if d.AudioIndex >= 0 {
		a = append(a, "-map", "0:"+strconv.Itoa(d.AudioIndex))
	} else {
		a = append(a, "-an")
	}
	a = append(a, "-sn", "-dn")

	if !transcode {
		a = append(a, "-c:v", "copy")
		switch {
		case normCodec(d.VideoCodec) == "hevc" && d.KeepDV:
			// the mp4 muxer writes the configuration record only when
			// allowed unofficial boxes (checked with ffmpeg 7.1)
			a = append(a, "-tag:v", "dvh1", "-strict", "unofficial")
		case normCodec(d.VideoCodec) == "hevc":
			a = append(a, "-tag:v", "hvc1")
		}
	} else {
		enc := encodeArgs(hw, encodeOpts(d, burn))
		if burn {
			enc = burnFilter(enc, d.BurnSub)
		}
		a = append(a, enc...)
		a = append(a, "-force_key_frames", "expr:gte(t,n_forced*"+strconv.Itoa(segmentSeconds)+")")
	}

	if d.AudioIndex >= 0 {
		if d.AudioCopy {
			a = append(a, "-c:a", "copy")
			if d.AudioInput != "" && startSec > 0 {
				// the external file's demuxer starts at the cue before the
				// seek (a Matroska cluster: seconds) and a copy keeps those
				// packets: the muxer would then move the whole stream's start
				// to them. Dropped, the track starts where the video does.
				a = append(a, "-bsf:a", `noise=drop=lt(pts\,0)`)
			}
		} else {
			if d.AudioInput != "" && !boost { // the graph has it
				a = append(a, atempoArgs(d.AudioInputTempo)...)
			}
			a = append(a, "-c:a", "aac", "-b:a", "192k", "-ac", "2")
		}
	}

	a = append(a, "-f", "hls", "-hls_time", strconv.Itoa(segmentSeconds),
		"-hls_playlist_type", "event", "-hls_list_size", "0",
		"-hls_flags", "independent_segments")
	if d.FMP4 {
		a = append(a, "-hls_segment_type", "fmp4", "-hls_fmp4_init_filename", "init.mp4")
		if !d.VideoCopy {
			// a transcode may be restarted at a far segment (hls_complete.go):
			// frag_discont puts -output_ts_offset into each fragment's tfdt
			// instead of an edit list in init.mp4, so every run writes the same
			// init.mp4 and the segments of all runs share one timeline
			a = append(a, "-hls_segment_options", "movflags=+frag_discont")
		}
		a = append(a, "-hls_segment_filename", filepath.Join(outDir, "seg%05d.m4s"))
	} else {
		a = append(a, "-hls_segment_type", "mpegts",
			"-hls_segment_filename", filepath.Join(outDir, "seg%05d.ts"))
	}
	return append(a, filepath.Join(outDir, "index.m3u8"))
}

// videoDecodeArgs are the input options for decoding a transcode's source
// on the GPU: qsv or vaapi when the GPU decodes the codec (the frames stay
// on it), cuda for nvenc (NVDEC, frames back in system memory; ffmpeg
// decodes in software what it cannot), videotoolbox on macOS. A vaapi
// encode of software-decoded frames still needs its device.
func videoDecodeArgs(hw, codec, pixFmt string) []string {
	switch {
	case hw == HWQSV && qsvDecodable(codec, pixFmt):
		return []string{"-hwaccel", "qsv", "-hwaccel_output_format", "qsv"}
	case hw == HWVAAPI && vaapiDecodable(codec, pixFmt):
		return []string{"-hwaccel", "vaapi", "-hwaccel_device", vaapiDevice(), "-hwaccel_output_format", "vaapi"}
	case hw == HWVAAPI:
		return hwDeviceArgs(hw)
	case hw == HWNVENC:
		return []string{"-hwaccel", "cuda"}
	case hw == HWVideoToolbox:
		return []string{"-hwaccel", "videotoolbox"}
	}
	return nil
}

// transcodeDecodeArgs are videoDecodeArgs for a transcode tone-mapped as
// tonemap says: Vulkan's needs the decoder on the device it shares.
func transcodeDecodeArgs(hw, codec, pixFmt, tonemap string) []string {
	if hw == HWVAAPI && tonemap == TonemapVulkan {
		return append(vulkanDevices(vaapiDevice()), "-hwaccel", "vaapi", "-hwaccel_device", "va", "-hwaccel_output_format", "vaapi")
	}
	return videoDecodeArgs(hw, codec, pixFmt)
}

// qsvVAAPIDevices map QSV frames to VA-API and back (qsvTonemap, qsvScale):
// the options go before -hwaccel qsv.
func qsvVAAPIDevices() []string {
	return []string{"-init_hw_device", "vaapi=va:" + vaapiDevice(), "-init_hw_device", "qsv=qs@va", "-filter_hw_device", "qs"}
}

// qsvResizes reports whether a QSV transcode to the even height h of a source
// of height sourceH changes the picture's size (h 0 keeps it).
func qsvResizes(h, sourceH int) bool { return h > 0 && h != sourceH }

// qsvNeedsVAAPI reports whether the QSV transcode of a source to targetH
// (as a decision or a plan says it, not yet made even) needs the VA-API
// device beside the QSV one: the iGPU decodes it and VA-API scales it
// (qsvScale) or tone-maps it (qsvTonemap).
func qsvNeedsVAAPI(codec, pixFmt string, targetH, sourceH int, tonemap string) bool {
	return tonemap == "gpu" || qsvDecodable(codec, pixFmt) && qsvResizes(targetH&^1, sourceH)
}

// qsvTonemap scales (h > 0) and tone-maps QSV frames with VA-API's filters
// on the same GPU, and hands them back to the QSV encoder.
func qsvTonemap(h int) string {
	vf := "hwmap=derive_device=vaapi,"
	if h > 0 {
		vf += "scale_vaapi=w=-2:h=" + strconv.Itoa(h) + ","
	}
	return vf + vaapiTonemap + ",hwmap=derive_device=qsv,format=qsv"
}

// hwDeviceArgs open the encoder's device when the frames come from the
// CPU (vaapi uploads them; the other encoders open their own).
func hwDeviceArgs(hw string) []string {
	if hw == HWVAAPI {
		return []string{"-init_hw_device", "vaapi=va:" + vaapiDevice(), "-filter_hw_device", "va"}
	}
	return nil
}

// vaapiDecodable reports whether a VA-API GPU decodes the source (as
// qsvDecodable, without AV1: Intel before Tiger Lake and AMD before RDNA2
// have no AV1 decoder; the CPU decodes it, the GPU still encodes).
func vaapiDecodable(codec, pixFmt string) bool {
	return normCodec(codec) != "av1" && qsvDecodable(codec, pixFmt)
}

// encOpts describe a video re-encode: the source (codec, pixFmt, sourceH,
// transfer: its HDR transfer), the output (h, maxBitrate, hevc), swFrames:
// the frames reach the filter in system memory even when the GPU could
// decode the source (a burned-in subtitle's overlay), tonemap: Decision.Tonemap.
type encOpts struct {
	codec, pixFmt     string
	swFrames          bool
	h, sourceH        int
	maxBitrate        int64
	tonemap, transfer string
	hevc              bool
}

// encodeOpts are the encOpts of a decision's transcode.
func encodeOpts(d Decision, swFrames bool) encOpts {
	return encOpts{codec: d.VideoCodec, pixFmt: d.SourcePixFmt, swFrames: swFrames, h: d.TargetHeight, sourceH: d.SourceHeight,
		maxBitrate: d.MaxBitrate, tonemap: d.Tonemap, transfer: d.HDRTransfer, hevc: d.OutHEVC}
}

// encodeArgs are the output options re-encoding the video as o says (filter,
// encoder, rate control): to H.264, or HEVC (hvc1-tagged, for fMP4 segments),
// HDR tone-mapped to SDR on the GPU or the CPU. HLS and device copies share
// them.
func encodeArgs(hw string, o encOpts) []string {
	cpuTM := o.tonemap == "cpu"
	gpuTM := o.tonemap == "gpu"
	qsvDecode := hw == HWQSV && qsvDecodable(o.codec, o.pixFmt) && !cpuTM
	var a []string
	h := o.h &^ 1 // encoders need even dimensions
	rate := []string{}
	if o.maxBitrate > 0 {
		rate = []string{"-maxrate", strconv.FormatInt(o.maxBitrate, 10), "-bufsize", strconv.FormatInt(2*o.maxBitrate, 10)}
	}
	// the CPU's chain: scaled, tone-mapped when asked, in pixFmt
	sw := func(pixFmt string) string {
		if cpuTM {
			s := cpuTonemap(o.transfer) + ",format=" + pixFmt
			if h > 0 {
				s = "scale=-2:" + strconv.Itoa(h) + "," + s
			}
			return s
		}
		return scaleFilter(h, pixFmt)
	}
	enc := func(h264, hevc string) string {
		if o.hevc {
			return hevc
		}
		return h264
	}
	tag := func() {
		if o.hevc {
			a = append(a, "-tag:v", "hvc1") // AVPlayer plays only hvc1-tagged HEVC
		}
	}
	switch hw {
	case "qsv":
		// Frames stay on the iGPU when it decoded them: VA-API's scaler and
		// tone mapper (qsvFrames, qsvTonemap) work on them there, and they go
		// to the encoder as they are when they need nothing. Otherwise
		// software decode feeds nv12 system frames (an overlay's too:
		// swFrames).
		vf := sw("nv12")
		if qsvDecode && !o.swFrames {
			vf = qsvFrames(h, o.sourceH, bitDepth("", o.pixFmt) >= 10, "nv12")
			if gpuTM {
				// vpp_qsv's own tonemap=1 leaves the picture as it is (iHD,
				// ffmpeg 7.1): the frames go to VA-API's tone mapping and back
				vf = qsvTonemap(h)
			}
		}
		// Alder Lake + iHD only opens the encoder in low-power (VDEnc)
		// mode with bitrate or CQP rate control; ICQ (-global_quality) fails.
		br, maxrate := qsvBitrate(h, o.sourceH, o.maxBitrate)
		// passthrough: the default CFR sync duplicated ~40 frames at the
		// start of a picture scaled on the GPU (found with vpp_qsv: the
		// picture ran behind the sound); the frames keep their own time, in
		// the fine time base (encTimeBase).
		if vf != "" {
			a = append(a, "-vf", vf)
		}
		a = append(a, "-fps_mode", "passthrough")
		a = append(a, encTimeBaseArgs("v")...)
		a = append(a, "-c:v", enc("h264_qsv", "hevc_qsv"))
		if !o.hevc || encLowPower("hevc_qsv") {
			a = append(a, "-low_power", "1")
		}
		a = append(a, "-preset", "veryfast",
			"-b:v", strconv.FormatInt(br, 10), "-maxrate", strconv.FormatInt(maxrate, 10),
			"-bufsize", strconv.FormatInt(2*maxrate, 10), "-forced_idr", "1")
		tag()
		rate = nil
	case HWVAAPI:
		// GPU-decoded frames are scaled (10-bit becomes nv12) and tone-mapped
		// on the GPU; software frames are scaled (and tone-mapped) by the
		// CPU and uploaded.
		vf := sw("nv12") + ",hwupload"
		if !o.swFrames && !cpuTM && vaapiDecodable(o.codec, o.pixFmt) {
			switch {
			case o.tonemap == TonemapVulkan:
				vf = vulkanTonemap(h)
			case gpuTM && h > 0:
				vf = "scale_vaapi=w=-2:h=" + strconv.Itoa(h) + "," + vaapiTonemap
			case gpuTM:
				vf = vaapiTonemap
			case h > 0:
				vf = "scale_vaapi=w=-2:h=" + strconv.Itoa(h) + ":format=nv12"
			default:
				vf = "scale_vaapi=format=nv12"
			}
		}
		br, maxrate := qsvBitrate(h, o.sourceH, o.maxBitrate)
		e := enc("h264_vaapi", "hevc_vaapi")
		a = append(a, "-vf", vf, "-c:v", e)
		if encLowPower(e) {
			a = append(a, "-low_power", "1")
		}
		a = append(a, "-rc_mode", "VBR", "-b:v", strconv.FormatInt(br, 10), "-maxrate", strconv.FormatInt(maxrate, 10),
			"-bufsize", strconv.FormatInt(2*maxrate, 10))
		tag()
		rate = nil
	case HWNVENC:
		// NVDEC hands back system frames: the CPU scales (and tone-maps),
		// NVENC encodes; -forced-idr makes the forced segment keyframes IDR
		br, maxrate := qsvBitrate(h, o.sourceH, o.maxBitrate)
		a = append(a, "-vf", sw("yuv420p"), "-c:v", enc("h264_nvenc", "hevc_nvenc"), "-preset", "p4", "-rc", "vbr",
			"-b:v", strconv.FormatInt(br, 10), "-maxrate", strconv.FormatInt(maxrate, 10),
			"-bufsize", strconv.FormatInt(2*maxrate, 10), "-forced-idr", "1")
		tag()
		rate = nil
	case "videotoolbox":
		br := "6M"
		if o.maxBitrate > 0 && o.maxBitrate < 6_000_000 {
			br = strconv.FormatInt(o.maxBitrate, 10)
		}
		a = append(a, "-vf", sw("yuv420p"), "-c:v", enc("h264_videotoolbox", "hevc_videotoolbox"), "-b:v", br)
		tag()
	default:
		// software: always H.264 (libx265 is too slow for live playback)
		a = append(a, "-vf", sw("yuv420p"), "-c:v", "libx264", "-preset", "veryfast",
			"-crf", "23", "-sc_threshold", "0")
	}
	// no -enc_time_base here: only the QSV case runs with -fps_mode
	// passthrough (encTimeBase)
	return append(a, rate...)
}

func scaleFilter(h int, pixFmt string) string {
	if h > 0 {
		return "scale=-2:" + strconv.Itoa(h) + ",format=" + pixFmt
	}
	return "format=" + pixFmt
}

// encTimeBase is the time base of the video encoder on the encodes that run
// with -fps_mode passthrough (the QSV ones and the optimizer's). ffmpeg sets it
// to 1/frame_rate even then, and a source whose segments run faster than its
// nominal rate has frames that share a tick: their timestamps collapse and the
// picture stutters. The 90 kHz clock of MPEG-TS is finer than any spacing.
// Only with passthrough: under a constant-rate sync (the hls muxer's default)
// the time base is the output's frame rate, and 1:90000 made ffmpeg write every
// frame thousands of times. The other encoders keep their own; never -r 1000
// either, that is a frame rate too.
const encTimeBase = "1:90000"

// encTimeBaseArgs are the -enc_time_base option for the output streams that
// spec ("v", or an output index) names: the audio encoders, which an output
// of the same command may have, keep their own.
func encTimeBaseArgs(spec string) []string {
	return []string{"-enc_time_base:" + spec, encTimeBase}
}

// qsvFrames is the filter chain from the QSV decoder's frames, which stay on
// the iGPU, to what the QSV encoder takes: pixFmt (nv12, or p010le for 10
// bits) frames of height h (0 or the source's own: the size stays).
//   - A resize is VA-API's, on the same GPU (qsvScale). The iGPU's own
//     vpp_qsv and scale_qsv round each frame's timestamp to 1/frame_rate,
//     which collapses those of a segment that runs faster than the nominal
//     rate; scaling on the CPU instead costs 1-2 cores of a 4K source.
//   - No resize and the decoder's layout is the encoder's: "" and the frames
//     go to the encoder as they are.
//   - No resize but another depth (10-bit to 8): the CPU downloads and
//     converts.
func qsvFrames(h, sourceH int, deep bool, pixFmt string) string {
	if qsvResizes(h, sourceH) {
		return qsvScale(h, pixFmt)
	}
	decoded := qsvDecoded(deep)
	if decoded == pixFmt {
		return ""
	}
	return "hwdownload,format=" + decoded + "," + scaleFilter(0, pixFmt)
}

// qsvScale scales QSV frames to height h (the width follows) and to pixFmt
// (nv12 or p010le; the GPU says p010) with VA-API's scaler on the same GPU,
// and hands them back to the QSV encoder. The devices are qsvVAAPIDevices'.
func qsvScale(h int, pixFmt string) string {
	if pixFmt == "p010le" {
		pixFmt = "p010"
	}
	return "hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=" + strconv.Itoa(h) + ":format=" + pixFmt + ",hwmap=derive_device=qsv,format=qsv"
}

// qsvDecoded is the pixel format of the QSV decoder's frames once
// downloaded: what hwdownload must be told to expect (it converts nothing).
func qsvDecoded(deep bool) string {
	if deep {
		return "p010le" // p010 on the GPU
	}
	return "nv12"
}

// qsvDecodable reports whether the Alder Lake iGPU decodes the source:
// H.264 8-bit, HEVC/VP9/AV1 8- and 10-bit, 4:2:0 only. Unknown pixel
// formats are assumed 8-bit 4:2:0.
func qsvDecodable(codec, pixFmt string) bool {
	switch pixFmt {
	case "", "yuv420p", "yuvj420p", "nv12":
	case "yuv420p10le", "p010le":
		if normCodec(codec) == "h264" {
			return false
		}
	default:
		return false
	}
	switch normCodec(codec) {
	case "h264", "hevc", "vp9", "av1":
		return true
	}
	return false
}

// qsvBitrate picks the H.264 target bitrate for the output height (the
// target, else the source; unknown = 1080p) and the VBV max rate, both
// capped by the client's limit.
func qsvBitrate(target, source int, limit int64) (br, maxrate int64) {
	h := target
	if h <= 0 {
		h = source
	}
	switch {
	case h <= 0:
		br = 8_000_000
	case h <= 480:
		br = 2_000_000
	case h <= 720:
		br = 4_000_000
	case h <= 1080:
		br = 8_000_000
	case h <= 1440:
		br = 12_000_000
	default:
		br = 20_000_000
	}
	maxrate = br * 3 / 2
	if limit > 0 {
		br, maxrate = min(br, limit), min(maxrate, limit)
	}
	return br, maxrate
}

// tailBuf keeps the last max bytes written to it.
type tailBuf struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

// reSecretParam matches the internal stream token in URLs ffmpeg prints.
var reSecretParam = regexp.MustCompile(`([?&]k=)[^&\s"']+`)

// String returns the tail with URL tokens redacted (it ends up in logs).
func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return reSecretParam.ReplaceAllString(strings.TrimSpace(string(t.b)), "${1}…")
}

// burnFilter moves the -vf chain of the encoder options into a
// filter_complex that first overlays the image subtitle stream sub.
func burnFilter(enc []string, sub int) []string {
	out := make([]string, 0, len(enc)+4)
	chain := "null"
	for i := 0; i < len(enc); i++ {
		if enc[i] == "-vf" && i+1 < len(enc) {
			chain = enc[i+1]
			i++
			continue
		}
		out = append(out, enc[i])
	}
	fc := "[0:v:0][0:" + strconv.Itoa(sub) + "]overlay=eof_action=pass:format=auto," + chain + "[v]"
	return append([]string{"-filter_complex", fc, "-map", "[v]"}, out...)
}
