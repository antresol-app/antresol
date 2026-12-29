package channels

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/subtitles"
)

// Program is what a channel plays at some time: its schedule entry and the
// file to read.
type Program struct {
	Entry
	Path  string
	Probe media.ProbeResult
	// Tracks are its audio and subtitle tracks under their keys (nil: Plan
	// of the probe alone).
	Tracks *Tracks
	// URL and Headers: a title outside the library plays this stream
	// (a loopback URL, media.LiveInput.Check) instead of Path; Release
	// (when set) is called once it is over.
	URL     string
	Headers map[string]string
	Release func()
	// Skip: nothing plays in this programme (a title outside the library
	// that would not play); the stream goes on with the next one.
	Skip bool
}

// fileSec is where in the file schedule time t of the programme is (its
// entry may start inside the file: an episode with its intro cut).
func (p Program) fileSec(t time.Time) float64 {
	return float64(p.OffsetMs)/1000 + t.Sub(p.Start).Seconds()
}

// external: a title from outside the library.
func (p Program) external() bool { return p.URL != "" || p.ExtraID != 0 }

// Source finds the programme of a channel at t (on air at t, else the
// next one); ErrNothing when there is none. TrackSet makes a run's track
// set from what is scheduled from then on (Service: the schedule's next
// 48 h, cheaply).
type Source interface {
	Program(ctx context.Context, channel int64, t time.Time) (Program, error)
	TrackSet(ctx context.Context, channel int64, from time.Time) TrackSet
}

// SetHorizon: a run's track set covers the programmes that can air in
// it — the schedule's next 48 h (its whole length ahead).
const SetHorizon = 48 * time.Hour

var (
	// ErrBusy: Max channels are encoding already.
	ErrBusy = errors.New("channels: too many live channels")
	// ErrNotReady: the channel's first segments are not there yet.
	ErrNotReady = errors.New("channels: live stream not ready")
	// ErrNoSegment: no such segment (never made, or deleted).
	ErrNoSegment = errors.New("channels: no such segment")
	// ErrClosed: the server is shutting down.
	ErrClosed = errors.New("channels: closed")
)

// liveDir is the name of a channel run's directory (<channel>-<run>).
var liveDir = regexp.MustCompile(`^\d+-\d+$`)

var (
	segName       = regexp.MustCompile(`^seg(\d{1,12})\.ts$`)
	audioName     = regexp.MustCompile(`^a(\d{1,2})-(\d{1,12})\.ts$`)
	runSeg        = regexp.MustCompile(`^(?:seg|a\d{1,2}-)(\d{1,12})\.ts$`)
	vttName       = regexp.MustCompile(`^s-(\d{1,2})-(\d{1,12})\.vtt$`)
	renditionName = regexp.MustCompile(`^(audio|subs)-(\d{1,2})\.m3u8$`)
)

// Live runs one HLS encoder per watched channel, shared by all its
// viewers. A channel starts on its first playlist request, at the
// programme on air and its offset, and stops IdleTimeout after the last
// request. Each programme is one ffmpeg (media.LiveArgs) writing into the
// channel's directory with one numbering and one timeline; Live writes
// the live playlist itself (a sliding window, a discontinuity at each
// programme boundary).
//
// Zero values pick defaults: Max 3, IdleTimeout 60 s, ZapIdle 10 s, Window 10 segments,
// Keep 30 segments, Lead 20 s, MaxLag 30 s, ReadyWait 20 s, ReadySegments
// 2, ReadRate 1 (a negative ReadRate reads at full speed: tests), Width ×
// Height 1920×1080.
type Live struct {
	FFmpeg string
	HW     string
	// Accel, when set, replaces HW: the hardware settings when a programme starts
	Accel  *media.Accel
	Dir    string
	Source Source

	Max         int
	IdleTimeout time.Duration
	// ZapIdle: a channel nobody asked for this long gives its place to a
	// new one when Max are running (a viewer switched channels).
	ZapIdle       time.Duration
	Window, Keep  int
	Lead, MaxLag  time.Duration
	ReadyWait     time.Duration
	ReadySegments int
	ReadRate      float64
	Width, Height int
	Bitrate       int64
	Now           func() time.Time

	once  sync.Once
	root  context.Context
	stop  context.CancelFunc
	mu    sync.Mutex
	chans map[runKey]*liveChan
	runs  int64
	wg    sync.WaitGroup
	shut  bool
}

type liveSeg struct {
	seq  int64
	dur  float64
	disc bool // the first segment of a programme after another
	// prog: the programme it belongs to; adur the length of each of its
	// audio outputs' segment of this number; pts its first video PTS and
	// at where it starts in the programme (seconds, from the PTS).
	prog *liveProg
	adur []float64
	pts  int64
	at   float64
}

// liveProg is one programme's encode: its audio outputs (audio[n] is the
// output audio rendition n plays) and its subtitle tracks (subs[n] the
// one of subtitle rendition n; nil: none, empty WebVTT).
type liveProg struct {
	outs  int
	audio []int
	subs  []*liveSubs
	p0    int64 // the PTS of its first segment
	hasP0 bool
}

// liveSubs are the cues of a programme's subtitle output read so far.
type liveSubs struct {
	path  string
	size  int64
	cues  []cue
	final bool
}

// Variant is a lower quality of a channel's stream («Качество» of the
// players): a picture at most Height lines high and Bitrate bits a second.
// The zero value (or one at or above the channel's own) is the channel's
// own stream. Each variant of a channel is a run of its own: its own
// encoder, numbering and directory, shared by everyone watching that
// variant.
type Variant struct {
	Height  int
	Bitrate int64
}

type variantKey struct{}

// WithVariant is ctx asking Live for variant v of a channel (Playlist,
// Segment, VTT).
func WithVariant(ctx context.Context, v Variant) context.Context {
	return context.WithValue(ctx, variantKey{}, v)
}

// runKey is a run's channel and its picture (h×w at br; zero: the channel's own).
type runKey struct {
	id   int64
	w, h int
	br   int64
}

// label names a variant's run in the log ("" the channel's own).
func (k runKey) label() string {
	if k.h == 0 {
		return ""
	}
	return " (" + strconv.Itoa(k.h) + "p)"
}

// key is the run of channel id ctx asks for.
func (l *Live) key(ctx context.Context, id int64) runKey {
	v, _ := ctx.Value(variantKey{}).(Variant)
	_, h, br := l.size()
	if v.Height <= 0 || v.Height >= h {
		v.Height = h
	}
	if v.Bitrate <= 0 || v.Bitrate >= br {
		v.Bitrate = br
	}
	if v.Height == h && v.Bitrate == br {
		return runKey{id: id}
	}
	// the channel's shape at that height (even sizes)
	w, _, _ := l.size()
	return runKey{id: id, w: (w*v.Height/h + 1) &^ 1, h: v.Height &^ 1, br: v.Bitrate}
}

// size is the channel's own picture and bit rate.
func (l *Live) size() (w, h int, br int64) {
	w, h, br = l.Width, l.Height, l.Bitrate
	if w <= 0 || h <= 0 {
		w, h = 1920, 1080
	}
	if br <= 0 {
		br = 6_000_000
	}
	return w, h, br
}

// picture is the run's picture and bit rate.
func (l *Live) picture(k runKey) (w, h int, br int64) {
	if k.h > 0 {
		return k.w, k.h, k.br
	}
	return l.size()
}

type liveChan struct {
	id     int64
	key    runKey
	dir    string
	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	segs     []liveSeg // newest last
	discGone int       // discontinuities of segments already dropped
	changed  chan struct{}
	last     time.Time // last request
	err      error     // why the encoder stopped (nil: still running)
	set      TrackSet  // the run's renditions (made before its first segment)
	hasSet   bool
	// the run's start, for its log line once its first segment is out:
	// when it started, how long its set and first programme took
	started        time.Time
	setTook, pTook time.Duration
	// why the run was ended from outside (its log line when it stops)
	why string
}

// Span is how far from the clock what a viewer of a channel is served may
// lie: behind, the kept segments and the lag allowed (MaxLag); ahead, the
// lead the stream bursts to (Lead) and one segment more. Now is the
// clock it is measured against.
func (l *Live) Span() (behind, ahead time.Duration, now time.Time) {
	l.init()
	seg := time.Duration(media.LiveSegmentSeconds) * time.Second
	return time.Duration(l.Keep)*seg + l.MaxLag, l.Lead + seg, l.Now()
}

func (l *Live) init() {
	l.once.Do(func() {
		if l.Max == 0 {
			l.Max = 3
		}
		if l.IdleTimeout == 0 {
			l.IdleTimeout = 60 * time.Second
		}
		if l.ZapIdle == 0 {
			l.ZapIdle = 10 * time.Second
		}
		if l.Window == 0 {
			l.Window = 10
		}
		if l.Keep == 0 {
			l.Keep = 30
		}
		if l.Keep < l.Window {
			l.Keep = l.Window
		}
		if l.Lead == 0 {
			l.Lead = 20 * time.Second
		}
		if l.MaxLag == 0 {
			l.MaxLag = 30 * time.Second
		}
		if l.ReadyWait == 0 {
			l.ReadyWait = 20 * time.Second
		}
		if l.ReadySegments == 0 {
			l.ReadySegments = 2
		}
		if l.ReadRate == 0 {
			l.ReadRate = 1
		}
		if l.Now == nil {
			l.Now = time.Now
		}
		if l.FFmpeg == "" {
			l.FFmpeg = "ffmpeg"
		}
		l.chans = map[runKey]*liveChan{}
		l.root, l.stop = context.WithCancel(context.Background())
		// directories of an earlier process (a crash) go
		if es, err := os.ReadDir(l.Dir); err == nil {
			for _, e := range es {
				if liveDir.MatchString(e.Name()) && e.IsDir() {
					os.RemoveAll(filepath.Join(l.Dir, e.Name()))
				}
			}
		}
	})
}

// Running returns the channels encoding now.
func (l *Live) Running() []int64 {
	l.init()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []int64
	for k := range l.chans {
		if !slices.Contains(out, k.id) {
			out = append(out, k.id)
		}
	}
	return out
}

// channel returns the run k, starting it when start is set.
func (l *Live) channel(k runKey, start bool) (*liveChan, error) {
	l.init()
	id := k.id
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.shut {
		return nil, ErrClosed
	}
	if c := l.chans[k]; c != nil {
		c.touch(l.Now())
		return c, nil
	}
	if !start {
		return nil, ErrNoSegment
	}
	if len(l.chans) >= l.Max {
		// a viewer who switched channels left one behind: its player asks
		// nothing any more (a watching one reloads the playlist every
		// segment), so it makes room at once instead of after IdleTimeout
		var stale *liveChan
		for _, c := range l.chans {
			if c.idle(l.Now(), l.ZapIdle) && (stale == nil || c.lastSeen().Before(stale.lastSeen())) {
				stale = c
			}
		}
		if stale == nil {
			return nil, ErrBusy
		}
		stale.mu.Lock()
		stale.why = "another channel took its place"
		stale.mu.Unlock()
		stale.cancel()
		delete(l.chans, stale.key) // its goroutine sees it gone and only cleans up
	}
	// a directory per run: a stopped run of the same channel may still be
	// removing its own
	l.runs++
	dir := filepath.Join(l.Dir, strconv.FormatInt(id, 10)+"-"+strconv.FormatInt(l.runs, 10))
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(l.root)
	c := &liveChan{id: id, key: k, dir: dir, cancel: cancel, done: make(chan struct{}), changed: make(chan struct{}), last: l.Now(), started: time.Now()}
	l.chans[k] = c
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		err := l.run(ctx, c)
		l.mu.Lock()
		if l.chans[k] == c {
			delete(l.chans, k)
		}
		l.mu.Unlock()
		c.mu.Lock()
		c.err = err
		why := c.why
		c.wakeLocked()
		c.mu.Unlock()
		switch {
		case err != nil:
			why = err.Error()
		case why == "":
			why = "the server stops"
		}
		log.Printf("channels: channel %d%s stopped after %s: %s", id, k.label(), time.Since(c.started).Round(time.Second), why)
		os.RemoveAll(dir)
		close(c.done)
	}()
	return c, nil
}

func (c *liveChan) touch(now time.Time) {
	c.mu.Lock()
	c.last = now
	c.mu.Unlock()
}

// Playlist returns a playlist of channel id: "index.m3u8" the master,
// "video.m3u8", "audio-<n>.m3u8" and "subs-<n>.m3u8" (renditions of the
// run's track set) the media playlists. The channel starts when it is not running; the answer waits
// (up to ReadyWait) for its first ReadySegments segments, video and every
// audio output.
func (l *Live) Playlist(ctx context.Context, id int64, name string) ([]byte, error) {
	render, ok := l.renderer(ctx, name)
	if !ok {
		return nil, ErrNoSegment
	}
	c, err := l.channel(l.key(ctx, id), true)
	if err != nil {
		return nil, err
	}
	deadline := time.NewTimer(l.ReadyWait)
	defer deadline.Stop()
	for {
		c.mu.Lock()
		n, ch, cerr := len(c.segs), c.changed, c.err
		c.mu.Unlock()
		select {
		case <-c.done:
			if cerr == nil {
				cerr = ErrNotReady
			}
			return nil, cerr
		default:
		}
		if n >= l.ReadySegments {
			return render(c)
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			if n > 0 {
				return render(c)
			}
			return nil, ErrNotReady
		}
	}
}

// renderer is the playlist of name (ErrNoSegment: a rendition the
// run's set does not have).
func (l *Live) renderer(ctx context.Context, name string) (func(*liveChan) ([]byte, error), bool) {
	media := func(k mediaKind) func(*liveChan) ([]byte, error) {
		return func(c *liveChan) ([]byte, error) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if k.audio > len(c.set.Audio) || k.sub > len(c.set.Subs) {
				return nil, ErrNoSegment
			}
			return renderMedia(c.segs, c.discGone, l.Window, k), nil
		}
	}
	switch name {
	case "index.m3u8":
		return func(c *liveChan) ([]byte, error) {
			c.mu.Lock()
			set := c.set
			c.mu.Unlock()
			if lang := nameLanguage(ctx); lang != "" {
				set = set.Localized(lang)
			}
			if p, ok := trackPrefs(ctx); ok {
				set = set.WithDefaults(p)
			}
			return l.master(set, c.key), nil
		}, true
	case "video.m3u8":
		return media(mediaKind{}), true
	}
	if m := renditionName.FindStringSubmatch(name); m != nil {
		n, _ := strconv.Atoi(m[2])
		if m[1] == "audio" && n < AudioCap {
			return media(mediaKind{audio: n + 1}), true
		}
		if m[1] == "subs" && n < SubCap {
			return media(mediaKind{sub: n + 1}), true
		}
	}
	return nil, false
}

// RunSet is the track set of channel id's run — its own stream's, else a
// variant's (false: not running, or its set not made yet).
func (l *Live) RunSet(id int64) (TrackSet, bool) {
	l.init()
	l.mu.Lock()
	c := l.chans[runKey{id: id}]
	if c == nil {
		for k, x := range l.chans {
			if k.id == id {
				c = x
				break
			}
		}
	}
	l.mu.Unlock()
	if c == nil {
		return TrackSet{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.set, c.hasSet
}

// master is the channel run's master playlist (fixed for the run: its
// track set and picture are).
func (l *Live) master(set TrackSet, k runKey) []byte {
	w, h, br := l.picture(k)
	return renderMaster(set, br*4/3+audioBitrate, br+audioBitrate, w, h)
}

// Segment returns the path and length of a segment of a running channel
// (seg<N>.ts the video, a<k>-<N>.ts an audio output's) in the run ctx
// asks for (WithVariant).
func (l *Live) Segment(ctx context.Context, id int64, name string) (string, float64, error) {
	var seq int64
	out := -1
	if m := segName.FindStringSubmatch(name); m != nil {
		seq, _ = strconv.ParseInt(m[1], 10, 64)
	} else if m := audioName.FindStringSubmatch(name); m != nil {
		out, _ = strconv.Atoi(m[1])
		seq, _ = strconv.ParseInt(m[2], 10, 64)
	} else {
		return "", 0, ErrNoSegment
	}
	c, err := l.channel(l.key(ctx, id), false)
	if err != nil {
		return "", 0, ErrNoSegment
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.segs {
		if s.seq != seq {
			continue
		}
		if out < 0 {
			return filepath.Join(c.dir, name), s.dur, nil
		}
		if out < len(s.adur) {
			return filepath.Join(c.dir, name), s.adur[out], nil
		}
	}
	return "", 0, ErrNoSegment
}

// VTT returns a subtitle segment of a running channel (s-<n>-<N>.vtt):
// the cues of the programme's track of subtitle rendition n within video
// segment N, empty when the programme has none (in the run ctx asks for).
func (l *Live) VTT(ctx context.Context, id int64, name string) ([]byte, error) {
	m := vttName.FindStringSubmatch(name)
	if m == nil {
		return nil, ErrNoSegment
	}
	slot, _ := strconv.Atoi(m[1])
	seq, _ := strconv.ParseInt(m[2], 10, 64)
	c, err := l.channel(l.key(ctx, id), false)
	if err != nil {
		return nil, ErrNoSegment
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if slot >= len(c.set.Subs) {
		return nil, ErrNoSegment
	}
	for _, s := range c.segs {
		if s.seq == seq {
			var cues []cue
			if s.prog != nil && slot < len(s.prog.subs) && s.prog.subs[slot] != nil {
				sub := s.prog.subs[slot]
				cues = sub.cues
			}
			return vttSegment(cues, s.at, s.dur, s.pts), nil
		}
	}
	return nil, ErrNoSegment
}

// Stop ends channel id's encoders, every variant's (an edited or
// deleted channel).
func (l *Live) Stop(id int64) {
	l.init()
	l.mu.Lock()
	var runs []*liveChan
	for k, c := range l.chans {
		if k.id == id {
			runs = append(runs, c)
		}
	}
	l.mu.Unlock()
	for _, c := range runs {
		c.mu.Lock()
		c.why = "the channel was changed"
		c.mu.Unlock()
		c.cancel()
		<-c.done
	}
}

// Close stops every channel and waits for their ffmpeg.
func (l *Live) Close() {
	l.init()
	l.mu.Lock()
	l.shut = true
	l.mu.Unlock()
	l.stop()
	l.wg.Wait()
}

// add appends new segments, drops the ones past keep (and their files) and
// wakes the waiters.
func (c *liveChan) add(segs []liveSeg, keep int) {
	if len(segs) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.segs) == 0 && c.discGone == 0 && !c.started.IsZero() {
		// how long a viewer waited for the stream, and on what
		log.Printf("channels: channel %d%s: first segment %.2f s after the start (track set %.2f s, programme %.2f s)",
			c.id, c.key.label(), time.Since(c.started).Seconds(), c.setTook.Seconds(), c.pTook.Seconds())
	}
	c.segs = append(c.segs, segs...)
	if n := len(c.segs) - keep; n > 0 {
		for _, s := range c.segs[:n] {
			if s.disc {
				c.discGone++
			}
			os.Remove(filepath.Join(c.dir, "seg"+strconv.FormatInt(s.seq, 10)+".ts"))
			for k := range s.adur {
				os.Remove(filepath.Join(c.dir, media.LiveAudioSegment(k, s.seq)))
			}
		}
		c.segs = append([]liveSeg(nil), c.segs[n:]...)
	}
	c.wakeLocked()
}

// runPlaylist reads the segments ffmpeg's own playlist lists (complete
// #EXTINF + name pairs only: the file may be half written).
func runPlaylist(b []byte) []liveSeg {
	var out []liveSeg
	sc := bufio.NewScanner(bytes.NewReader(b))
	dur := -1.0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			v, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			d, err := strconv.ParseFloat(v, 64)
			if err != nil {
				dur = -1
				continue
			}
			dur = d
		case line != "" && !strings.HasPrefix(line, "#") && dur >= 0:
			if m := runSeg.FindStringSubmatch(line); m != nil {
				seq, _ := strconv.ParseInt(m[1], 10, 64)
				out = append(out, liveSeg{seq: seq, dur: dur})
			}
			dur = -1
		}
	}
	return out
}

func (c *liveChan) lastSeen() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

func (c *liveChan) idle(now time.Time, d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Sub(c.last) > d
}

// run is a channel's encoder loop: programme after programme until the
// channel idles out or ctx ends.
func (l *Live) run(ctx context.Context, c *liveChan) error {
	now := l.Now()
	pos := now                                          // the schedule time encoded so far
	seq := now.Unix() / int64(media.LiveSegmentSeconds) // never a number a player saw before
	var tsOffset float64
	first := true
	fails := 0
	// the run's renditions, from what can air while somebody watches
	set := l.Source.TrackSet(ctx, c.id, now)
	c.mu.Lock()
	c.set, c.hasSet = set, true
	c.setTook = time.Since(c.started)
	c.mu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		now = l.Now()
		if c.idle(now, l.IdleTimeout) {
			c.idleOut()
			return nil
		}
		if pos.Before(now.Add(-l.MaxLag)) {
			// the encoder fell behind the schedule: catch up (skip)
			pos = now
		}
		asked := time.Now()
		p, err := l.Source.Program(ctx, c.id, pos)
		if first {
			c.mu.Lock()
			c.pTook += time.Since(asked)
			c.mu.Unlock()
		}
		if err != nil {
			if errors.Is(err, ErrNothing) {
				return fmt.Errorf("channels: channel %d has nothing to play", c.id)
			}
			return err
		}
		if p.Start.After(pos) {
			pos = p.Start // a gap in the schedule
		}
		if p.Skip {
			pos = p.End
			continue
		}
		rem := p.End.Sub(pos)
		if rem < 500*time.Millisecond {
			pos = p.End
			continue
		}
		// burst ahead until the stream leads the clock by Lead
		burst := (l.Lead - pos.Sub(now)).Seconds()
		burst = math.Max(0, math.Min(burst, l.Lead.Seconds()))
		segs, clean, err := l.encode(ctx, c, p, set, p.fileSec(pos), rem.Seconds(), seq, tsOffset, burst, !first)
		if p.Release != nil {
			p.Release()
		}
		if ctx.Err() != nil {
			return nil
		}
		var made float64
		for _, s := range segs {
			made += s.dur
		}
		if len(segs) == 0 && p.external() {
			// a stream from outside the library that would not play is
			// skipped and does not count: the library's programmes decide
			// whether the channel works
			log.Printf("channels: channel %d: the title outside the library (entry %d) gave nothing: %v", c.id, p.Seq, err)
			pos = p.End
			continue
		}
		if len(segs) == 0 {
			fails++
			log.Printf("channels: channel %d: %s at %.0f s gave nothing: %v", c.id, filepath.Base(p.Path), p.fileSec(pos), err)
			if fails >= 5 {
				return fmt.Errorf("channels: channel %d: %d programmes in a row failed: %w", c.id, fails, err)
			}
			pos = p.End // skip it
			continue
		}
		fails = 0
		first = false
		seq = segs[len(segs)-1].seq + 1
		// the next programme's timestamps start a little after this one's
		// end: its audio may run a few frames past the video
		tsOffset += made + tsGap
		if clean {
			pos = p.End
		} else {
			pos = pos.Add(time.Duration(made * float64(time.Second)))
		}
	}
}

// encode runs one programme's ffmpeg, adding its segments to c as they
// appear. clean: ffmpeg finished the stretch.
func (l *Live) encode(ctx context.Context, c *liveChan, p Program, set TrackSet, startSec, durSec float64, seq int64, tsOffset, burst float64, disc bool) ([]liveSeg, bool, error) {
	tr := Plan(p.Probe, nil, nil, PlanOptions{})
	if p.Tracks != nil {
		tr = *p.Tracks
	}
	w, h, br := l.picture(c.key)
	in := media.LiveInput{
		Input: p.Path, URL: p.URL, Headers: p.Headers, StartSec: startSec, DurationSec: durSec,
		Width: w, Height: h, Bitrate: br,
		TsOffset: tsOffset, StartNumber: seq, OutDir: c.dir, Playlist: "run.m3u8",
	}
	hw := l.HW
	if l.Accel != nil {
		hw = l.Accel.Mode()
	}
	if v := p.Probe.Video; v != nil {
		in.VideoCodec, in.PixFmt, in.SrcWidth, in.SrcHeight = v.Codec, v.PixFmt, v.Width, v.Height
		// HDR becomes SDR on the CPU (a live programme's GPU path does not tone-map)
		if l.Accel.Tonemap(media.HWNone, v.HDRTransfer(), false, false) != "" {
			in.HDRTransfer = v.HDRTransfer()
		}
	}
	if l.ReadRate > 0 {
		in.Throttle = media.Throttle{Rate: l.ReadRate, Burst: burst}
	}
	if p.URL != "" {
		if err := in.Check(); err != nil {
			return nil, false, err
		}
	} else if p.ExtraID != 0 {
		return nil, false, errors.New("channels: a title outside the library without a stream")
	}
	segs, clean, err := l.encodeTracks(ctx, c, in, tr, set, seq, disc, hw)
	if len(segs) == 0 && gpuRetries(hw) && ctx.Err() == nil {
		// the GPU refused (a codec it does not take): the CPU then
		log.Printf("channels: channel %d: %s failed (%v), retrying in software", c.id, hw, err)
		segs, clean, err = l.encodeTracks(ctx, c, in, tr, set, seq, disc, "none")
	}
	if len(segs) == 0 && ctx.Err() == nil {
		if own, changed := tr.ownOnly(p.Probe); changed {
			// an external voice-over or subtitle file ffmpeg could not read:
			// the file's own tracks then
			log.Printf("channels: channel %d: %s with its external tracks failed (%v), retrying without them", c.id, filepath.Base(p.Path), err)
			if gpuRetries(hw) {
				hw = media.HWNone
			}
			segs, clean, err = l.encodeTracks(ctx, c, in, own, set, seq, disc, hw)
		}
	}
	return segs, clean, err
}

// gpuRetries: a programme the GPU of hw refuses is encoded again in
// software (qsv, vaapi, nvenc; not videotoolbox, which takes any codec).
func gpuRetries(hw string) bool {
	return hw == media.HWQSV || hw == media.HWVAAPI || hw == media.HWNVENC
}

// ownOnly is t without external audio and subtitle files (changed: it
// had some).
func (t Tracks) ownOnly(p media.ProbeResult) (Tracks, bool) {
	changed := false
	audio := make([]AudioTrack, 0, len(t.Audio))
	for _, a := range t.Audio {
		if a.Source.External != "" {
			changed = true
			continue
		}
		audio = append(audio, a)
	}
	subs := make([]SubTrack, 0, len(t.Subs))
	for _, s := range t.Subs {
		if s.Pick.External != "" {
			changed = true
			continue
		}
		subs = append(subs, s)
	}
	t.Audio, t.Subs = audio, subs
	if t.Default.External != "" {
		changed = true
		t.Default = silence
		if len(p.Audio) > 0 {
			t.Default = AudioSource{Index: p.Audio[0].Index}
		}
	}
	return t, changed
}

// encodeTracks runs the programme's ffmpeg with the tracks tr in the
// renditions of set: one audio output per distinct source the renditions
// play (a file with one Russian track costs one audio output).
func (l *Live) encodeTracks(ctx context.Context, c *liveChan, in media.LiveInput, tr Tracks, set TrackSet, seq int64, disc bool, hw string) ([]liveSeg, bool, error) {
	srcs, picks := tr.Renditions(set)
	prog := &liveProg{audio: make([]int, len(srcs)), subs: make([]*liveSubs, len(picks))}
	var outs []AudioSource
	for i, src := range srcs {
		k := slices.Index(outs, src)
		if k < 0 {
			k = len(outs)
			outs = append(outs, src)
		}
		prog.audio[i] = k
	}
	prog.outs = len(outs)
	in.Audio = nil
	for _, o := range outs {
		in.Audio = append(in.Audio, media.LiveAudio{Input: o.External, Index: o.Index, OffsetMs: o.OffsetMs, Tempo: o.Tempo, Copy: o.Copy})
	}
	if in.URL != "" {
		// a stream nobody probed: its first audio stream instead of silence
		for k := range in.Audio {
			if in.Audio[k].Input == "" && in.Audio[k].Index < 0 {
				in.Audio[k].Index = media.LiveFirstAudio
			}
		}
	}
	in.Subs = nil
	for j, sp := range picks {
		if sp == nil {
			continue
		}
		out := "sub" + strconv.FormatInt(seq, 10) + "-" + strconv.Itoa(j) + ".vtt"
		ls := media.LiveSub{Index: sp.Index, Codec: sp.Codec, Out: out}
		if sp.External != "" {
			// read here and handed to ffmpeg as UTF-8 (old .srt files are
			// Windows-1251, some UTF-16)
			b, err := os.ReadFile(sp.External)
			if err != nil || len(b) > maxSubFile {
				log.Printf("channels: channel %d: subtitles %s left out: %v", c.id, filepath.Base(sp.External), err)
				continue
			}
			src := filepath.Join(c.dir, "subsrc"+strconv.FormatInt(seq, 10)+"-"+strconv.Itoa(j)+filepath.Ext(sp.External))
			if err := os.WriteFile(src, []byte(subtitles.Decode(b)), 0o644); err != nil {
				continue
			}
			defer os.Remove(src)
			ls.Input = src
		}
		in.Subs = append(in.Subs, ls)
		prog.subs[j] = &liveSubs{path: filepath.Join(c.dir, out)}
	}
	// a run's own playlists and leftovers of an earlier try
	os.Remove(filepath.Join(c.dir, in.Playlist))
	for k := range outs {
		os.Remove(filepath.Join(c.dir, media.LiveAudioPlaylist(k)))
	}
	for _, sub := range prog.subs {
		if sub != nil {
			os.Remove(sub.path)
		}
	}
	return l.runFFmpeg(ctx, c, media.LiveArgs(hw, in), media.LiveSubArgs(in), in.Playlist, prog, disc)
}

// maxSubFile bounds a subtitle file read for a programme.
const maxSubFile = 8 << 20

// audioBitrate is each audio output's bit rate (media.LiveArgs).
const audioBitrate = 192_000

// startFFmpeg starts ffmpeg with args. The error channel gets its exit
// (once); the returned stderr holds the first of what it said.
func (l *Live) startFFmpeg(ctx context.Context, args []string) (*limited, <-chan error, error) {
	cmd := exec.CommandContext(ctx, l.FFmpeg, args...)
	cmd.WaitDelay = 2 * time.Second
	stderr := &limited{n: 4096}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return stderr, exited, nil
}

// liveRun is what runFFmpeg knows of one programme's encode: the segments
// it published and the playlists ffmpeg keeps listing them in.
type liveRun struct {
	l        *Live
	c        *liveChan
	prog     *liveProg
	playlist string // ffmpeg's own, in c.dir
	disc     bool   // its first segment follows another programme's

	got     []liveSeg           // published
	video   []liveSeg           // as ffmpeg listed them
	videoPl fileStamp           // the video playlist as last read
	audio   []map[int64]float64 // each audio output's segment lengths, by number
	audioPl []fileStamp

	// the stall check: the segments made when last looked, and since when
	lastN   int
	lastAt  time.Time
	stalled bool // logged already
}

// fileStamp is a file as it was when it was last read.
type fileStamp struct {
	size int64
	mod  time.Time
}

// readChanged reads path unless it is as it was at the last read: ffmpeg's
// playlists list every segment of the programme, and a new one comes every
// few seconds.
func (f *fileStamp) readChanged(path string) ([]byte, bool) {
	st, err := os.Stat(path)
	if err != nil || st.Size() == f.size && st.ModTime().Equal(f.mod) {
		return nil, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	f.size, f.mod = st.Size(), st.ModTime()
	return b, true
}

// collect publishes the segments that are complete: video listed and every
// audio output's own of it made (final: the programme is over, read the
// subtitles to the end).
func (r *liveRun) collect(final bool) {
	c, prog := r.c, r.prog
	if b, ok := r.videoPl.readChanged(filepath.Join(c.dir, r.playlist)); ok {
		r.video = runPlaylist(b)
	}
	for k := range r.audio {
		if b, ok := r.audioPl[k].readChanged(filepath.Join(c.dir, media.LiveAudioPlaylist(k))); ok {
			m := map[int64]float64{}
			for _, s := range runPlaylist(b) {
				m[s.seq] = s.dur
			}
			r.audio[k] = m
		}
	}
	// a segment goes out once every audio output has its own of it
	var fresh []liveSeg
	for _, s := range r.video[min(len(r.got), len(r.video)):] {
		s.adur = make([]float64, prog.outs)
		ok := true
		for k := range r.audio {
			d, has := r.audio[k][s.seq]
			ok = ok && has
			s.adur[k] = d
		}
		if !ok {
			break
		}
		pts, err := firstPTS(filepath.Join(c.dir, "seg"+strconv.FormatInt(s.seq, 10)+".ts"))
		if err != nil {
			log.Printf("channels: channel %d: segment %d: %v", c.id, s.seq, err)
			break
		}
		if !prog.hasP0 {
			prog.p0, prog.hasP0 = pts, true
		}
		s.prog, s.pts, s.at = prog, pts, float64(ptsSince(prog.p0, pts))/90000
		if len(r.got)+len(fresh) == 0 && r.disc {
			s.disc = true
		}
		fresh = append(fresh, s)
	}
	r.got = append(r.got, fresh...)
	c.mu.Lock()
	subsChanged := prog.readSubs(final)
	c.mu.Unlock()
	if len(fresh) > 0 {
		c.add(fresh, r.l.Keep)
	} else if subsChanged {
		c.wake()
	}
}

// dropUnpublished removes the files of segments past the last published
// one (an audio output's extra second, a video segment whose audio never
// came) and the subtitle outputs, whose cues are read.
func (r *liveRun) dropUnpublished() {
	last := int64(-1)
	if len(r.got) > 0 {
		last = r.got[len(r.got)-1].seq
	}
	for _, s := range r.video {
		if s.seq > last {
			os.Remove(filepath.Join(r.c.dir, "seg"+strconv.FormatInt(s.seq, 10)+".ts"))
		}
	}
	for k, m := range r.audio {
		for n := range m {
			if n > last {
				os.Remove(filepath.Join(r.c.dir, media.LiveAudioSegment(k, n)))
			}
		}
	}
	for _, sub := range r.prog.subs {
		if sub != nil {
			os.Remove(sub.path)
		}
	}
}

// checkStall logs, once, a programme that stops making segments while
// somebody watches: a stream standing still, with what ffmpeg said so far.
func (r *liveRun) checkStall(stderr *limited) {
	n := len(r.got)
	switch {
	case n != r.lastN:
		r.lastN, r.lastAt = n, time.Now()
	case !r.stalled && time.Since(r.lastAt) > stallAfter && !r.c.idle(r.l.Now(), 2*media.LiveSegmentSeconds*time.Second):
		r.stalled = true
		log.Printf("channels: channel %d%s: no new segment for %s (programme from segment %d, %d made): %s",
			r.c.id, r.c.key.label(), time.Since(r.lastAt).Round(time.Second), firstSeq(r.got), n, stderr)
	}
}

// runFFmpeg runs a programme's ffmpeg (args) and, beside it, the one of
// its subtitles (subArgs, media.LiveSubArgs; nil: none), which is stopped
// once the programme's own has finished (subGrace after it at most).
func (l *Live) runFFmpeg(ctx context.Context, c *liveChan, args, subArgs []string, playlist string, prog *liveProg, disc bool) ([]liveSeg, bool, error) {
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stderr, exited, err := l.startFFmpeg(rctx, args)
	if err != nil {
		return nil, false, err
	}
	stopSubs := l.startSubs(rctx, c, subArgs)
	r := &liveRun{l: l, c: c, prog: prog, disc: disc, playlist: playlist, lastAt: time.Now(),
		audio: make([]map[int64]float64, prog.outs), audioPl: make([]fileStamp, prog.outs)}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-exited:
			stopSubs()
			r.collect(true)
			r.dropUnpublished()
			if err != nil && ctx.Err() == nil {
				err = fmt.Errorf("%w: %s", err, stderr)
			}
			return r.got, err == nil, err
		case <-tick.C:
			r.collect(false)
			if c.idle(l.Now(), l.IdleTimeout) {
				c.idleOut()
				cancel() // nobody watches: exited picks it up
			}
			r.checkStall(stderr)
		}
	}
}

// subGrace: how long a programme's subtitle ffmpeg may go on after the
// programme's own finished (it reads alongside at the same rate, so it
// has the cues up to the programme's end by then or a moment later).
const subGrace = time.Second

// startSubs starts the subtitle ffmpeg of a programme (args nil: none) and
// returns what stops it: it waits up to subGrace for it to end by itself,
// then ends it. Its failure costs the programme its subtitles, never its
// picture.
func (l *Live) startSubs(ctx context.Context, c *liveChan, args []string) (stop func()) {
	if len(args) == 0 {
		return func() {}
	}
	sctx, cancel := context.WithCancel(ctx)
	stderr, exited, err := l.startFFmpeg(sctx, args)
	if err != nil {
		cancel()
		log.Printf("channels: channel %d: subtitles: %v", c.id, err)
		return func() {}
	}
	return func() {
		t := time.NewTimer(subGrace)
		defer t.Stop()
		select {
		case err := <-exited:
			if err != nil && sctx.Err() == nil {
				log.Printf("channels: channel %d: subtitles: %v: %s", c.id, err, stderr)
			}
			cancel()
			return // its exit comes once
		case <-t.C:
		}
		cancel()
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
		}
	}
}

// readSubs reads the programme's subtitle outputs again where they grew
// (c.mu held); true when there are new cues.
func (p *liveProg) readSubs(final bool) bool {
	changed := false
	for _, s := range p.subs {
		if s == nil || s.final {
			continue
		}
		st, err := os.Stat(s.path)
		if !final && (err != nil || st.Size() == s.size) {
			continue
		}
		b, err := os.ReadFile(s.path)
		if err != nil {
			s.final = final
			continue
		}
		s.size, s.final = int64(len(b)), final
		cues := parseVTT(b, final)
		changed = changed || len(cues) != len(s.cues)
		s.cues = cues
	}
	return changed
}

// wake tells the waiters something changed.
func (c *liveChan) wake() {
	c.mu.Lock()
	c.wakeLocked()
	c.mu.Unlock()
}

// wakeLocked is wake with c.mu held.
func (c *liveChan) wakeLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// stallAfter: a programme's ffmpeg that made no segment this long while
// somebody watches is logged (a segment is due every LiveSegmentSeconds;
// the first one of a programme after its seek and start).
const stallAfter = 4 * media.LiveSegmentSeconds * time.Second

// firstSeq is the number of the first segment of segs (-1: none).
func firstSeq(segs []liveSeg) int64 {
	if len(segs) == 0 {
		return -1
	}
	return segs[0].seq
}

// idleOut marks a run ending because nobody asked for it.
func (c *liveChan) idleOut() {
	c.mu.Lock()
	if c.why == "" {
		c.why = "nobody watched it"
	}
	c.mu.Unlock()
}

// tsGap separates the timelines of two programmes (seconds).
const tsGap = 0.25

// limited keeps the first n bytes written to it (ffmpeg's stderr, which
// exec copies in its own goroutine while the programme runs).
type limited struct {
	mu sync.Mutex
	b  bytes.Buffer
	n  int
}

func (w *limited) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if room := w.n - w.b.Len(); room > 0 {
		w.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// String is what was kept, trimmed.
func (w *limited) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.TrimSpace(w.b.String())
}
