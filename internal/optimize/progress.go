package optimize

import (
	"bytes"
	"slices"
	"strconv"
	"sync/atomic"
)

// progressWriter reads ffmpeg's -progress output (key=value lines on
// stdout) and reports how far the encode is, in percent of durUs, the
// source's duration in microseconds, through set. doneUs is the media time
// encoded so far: with the time ffmpeg ran, it gives the real speed. moves
// counts the changes of the figures that show the encode getting anywhere
// (progressKeys): any one of them may stand still in a healthy encode, as
// the time of ffmpeg 7.1 does while it waits for a sparse subtitle track.
type progressWriter struct {
	durUs  int64
	set    func(pct int)
	line   []byte
	doneUs atomic.Int64
	moves  atomic.Int64
	last   [len(progressKeys)]string // what each said last
}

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
	i := slices.Index(progressKeys[:], string(key))
	if i < 0 {
		return
	}
	if p.last[i] != string(v) {
		p.last[i] = string(v)
		p.moves.Add(1)
	}
	if string(key) != "out_time_us" {
		return
	}
	// "N/A" before the first frame is written
	us, err := strconv.ParseInt(string(v), 10, 64)
	if err != nil || us < 0 {
		return
	}
	p.doneUs.Store(us)
	if p.durUs <= 0 || p.set == nil {
		return
	}
	p.set(int(min(us*100/p.durUs, 100)))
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
