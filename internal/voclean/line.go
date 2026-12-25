package voclean

import (
	"slices"
	"time"
)

// Queued is a file waiting for its turn: Work is what is done to it.
type Queued struct {
	FileID int64
	ItemID int64
	Work   string
}

// The work of a Queued: the voice-over cleaned by subtraction (minutes), with
// the speech model (hours on a small machine), or its languages listened for.
const (
	WorkClean    = "clean"
	WorkModel    = "model"
	WorkLanguage = "language"
)

// Working is the file being worked on. Percent is known once its tracks are
// measured and being cleaned (Known); Left is then the time it still takes at
// the pace so far, the stretches it was held still left out (0: not known).
type Working struct {
	Queued
	Since   time.Time
	Known   bool
	Percent float64
	Left    time.Duration
}

// heldGap: a read that reports nothing for this long was held for a viewer.
const heldGap = time.Minute

// working is Working as it is kept.
type working struct {
	Queued
	since, start, last time.Time // of the turn, of the cleaning, of the last report
	frac               float64
	from               float64 // of frac: an earlier run's, not of this one's pace
}

func (j job) queued() Queued {
	q := Queued{FileID: j.fileID, ItemID: j.itemID, Work: WorkClean}
	switch {
	case j.dialogue != nil:
		q.Work = WorkDialogue
	case j.detect:
		q.Work = WorkLanguage
	case j.ml:
		q.Work = WorkModel
	}
	return q
}

// Line is the file being worked on (nil: none) and those after it, in the
// order they are taken, as the pass under way sees them (no pass: none).
func (w *Worker) Line() (*Working, []Queued) {
	w.lineMu.Lock()
	defer w.lineMu.Unlock()
	next := slices.Clone(w.next)
	if w.cur == nil {
		return nil, next
	}
	c := &Working{Queued: w.cur.Queued, Since: w.cur.since}
	if !w.cur.start.IsZero() {
		c.Known, c.Percent = true, 100*w.cur.frac
		if ran := w.cur.last.Sub(w.cur.start); w.cur.frac-w.cur.from >= 0.02 && ran > 0 {
			c.Left = time.Duration(float64(ran) * (1 - w.cur.frac) / (w.cur.frac - w.cur.from))
		}
	}
	return c, next
}

// Checked is when the queue was last read from the library (zero: not since
// the start): a Kick is answered once it is past the Kick.
func (w *Worker) Checked() time.Time {
	ms := w.checked.Load()
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// setLine keeps the files still waiting.
func (w *Worker) setLine(jobs []job, tried map[string]bool) {
	var next []Queued
	for _, j := range jobs {
		if !tried[j.key()] {
			next = append(next, j.queued())
		}
	}
	w.lineMu.Lock()
	defer w.lineMu.Unlock()
	w.next = next
}

// startWork: j has its turn; it leaves the waiting ones. endWork: it is over.
func (w *Worker) startWork(j job) {
	w.lineMu.Lock()
	defer w.lineMu.Unlock()
	q := j.queued()
	w.cur = &working{Queued: q, since: w.now()}
	if i := slices.Index(w.next, q); i >= 0 {
		w.next = slices.Delete(w.next, i, i+1)
	}
}

func (w *Worker) endWork() {
	w.lineMu.Lock()
	defer w.lineMu.Unlock()
	w.cur = nil
}

// cleaned is Input.Progress of a file of durationMs: a run over it begins
// anew at 0.
func (w *Worker) cleaned(durationMs int64) func(sec float64) {
	if durationMs <= 0 {
		return nil
	}
	return func(sec float64) {
		w.lineMu.Lock()
		defer w.lineMu.Unlock()
		if w.cur == nil {
			return
		}
		now, frac := w.now(), min(max(sec*1000/float64(durationMs), 0), 1)
		switch gap := now.Sub(w.cur.last); {
		case w.cur.start.IsZero() || frac < w.cur.frac:
			w.cur.start, w.cur.from = now, 0
		case gap > heldGap:
			w.cur.start = w.cur.start.Add(gap)
		}
		w.cur.last, w.cur.frac = now, frac
	}
}

// resumed is Input.Resumed: what was cleaned so far, in percent, was mostly an
// earlier run's work, and the pace counts from here.
func (w *Worker) resumed() int {
	w.lineMu.Lock()
	defer w.lineMu.Unlock()
	if w.cur == nil || w.cur.start.IsZero() {
		return 0
	}
	w.cur.start, w.cur.last, w.cur.from = w.now(), w.now(), w.cur.frac
	return int(100 * w.cur.frac)
}
