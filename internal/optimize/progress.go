package optimize

import (
	"bytes"
	"slices"
	"strconv"
	"sync/atomic"
)

// progressWriter reads ffmpeg's -progress output (key=value lines on stdout,
// each report ended by "progress=") and tells how far the encode is: reached,
// the media time encoded so far in microseconds, and through set the same in
// percent of durUs, the source's duration.
//
// reached is the time ffmpeg reports while that goes on. ffmpeg 7.1's can
// stand still while it waits for a sparse subtitle track, and it may say
// nothing at all: where the encode gets further and the time does not, the
// frames encoded, at rate (the source's frames a second), say how far. Without
// a rate, or a frame count (a copied cover picture's stays at one), it is
// reachedUnknown. With the time the encode ran, reached gives its real speed.
//
// moves counts the changes of the figures that show the encode getting
// anywhere (progressKeys).
type progressWriter struct {
	durUs   int64
	rate    float64 // 0: not known
	set     func(pct int)
	line    []byte
	reached atomic.Int64
	moves   atomic.Int64
	last    [len(progressKeys)]string // what each said last
	// as of the last report: the figures, and whether the time lags behind
	// the encode
	frames, size, timeUs int64
	lagging              bool
}

// reachedUnknown: the encode got further than its media time says, and nothing
// says how far.
const reachedUnknown = -1

// progressKeys: the frames encoded, the bytes written, the media time.
var progressKeys = [...]string{"frame", "total_size", "out_time_us"}

// maxProgressLine bounds a line that never ends: ffmpeg's are short, and
// anything longer is not a progress line.
const maxProgressLine = 4096

func (p *progressWriter) Write(b []byte) (int, error) {
	p.line = append(p.line, b...)
	for {
		i := bytes.IndexByte(p.line, '\n')
		if i < 0 {
			break
		}
		p.handle(p.line[:i])
		p.line = p.line[i+1:]
	}
	if len(p.line) > maxProgressLine {
		p.line = p.line[:0]
	}
	return len(b), nil
}

func (p *progressWriter) handle(line []byte) {
	key, v, ok := bytes.Cut(bytes.TrimSpace(line), []byte("="))
	if !ok {
		return
	}
	if string(key) == "progress" {
		p.report()
		return
	}
	i := slices.Index(progressKeys[:], string(key))
	if i >= 0 && p.last[i] != string(v) {
		p.last[i] = string(v)
		p.moves.Add(1)
	}
}

// report takes in the figures of a report that has ended.
func (p *progressWriter) report() {
	// "N/A" before the first packet is written, and none at all for the
	// frames of music
	figure := func(i int) int64 {
		n, err := strconv.ParseInt(p.last[i], 10, 64)
		if err != nil {
			return 0
		}
		return max(n, 0)
	}
	frames, size, timeUs := figure(0), figure(1), figure(2)
	switch {
	case timeUs != p.timeUs:
		p.lagging = false
	case frames > p.frames || p.size > 0 && size > p.size: // the first bytes are the header
		p.lagging = true
	}
	p.frames, p.size, p.timeUs = frames, size, timeUs

	var reached int64
	switch {
	case timeUs > 0 && !p.lagging:
		reached = timeUs
	case frames > 1 && p.rate > 0:
		reached = int64(float64(frames) / p.rate * 1e6)
		if p.durUs > 0 {
			reached = min(reached, p.durUs)
		}
	case frames > 1 || p.lagging:
		reached = reachedUnknown
	}
	p.reached.Store(reached)
	if reached > 0 && p.durUs > 0 && p.set != nil {
		p.set(int(min(reached*100/p.durUs, 100)))
	}
}

// tailBuffer keeps the last bytes written to it: the end of ffmpeg's error
// output is what says why it failed.
type tailBuffer struct{ b []byte }

const tailBytes = 2048

func (t *tailBuffer) Write(b []byte) (int, error) {
	t.b = append(t.b, b...)
	if len(t.b) > tailBytes {
		t.b = append(t.b[:0], t.b[len(t.b)-tailBytes:]...)
	}
	return len(b), nil
}

func (t *tailBuffer) String() string { return string(bytes.TrimSpace(t.b)) }
