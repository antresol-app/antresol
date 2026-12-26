package iptv

import (
	"context"
	"errors"
	"log"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/channels"
)

// Asking the model in batches, for the categories and the variants alike.
// A question the model cannot answer (channels.BatchFault: not JSON, empty,
// declined, cut off) concerns its items only: they are asked again in
// halves, after the others, and a single item it still cannot answer for is
// set aside for aiAside. Any other failure is the provider's: the round
// stops with a pause that grows from aiRetryMin to aiRetry (after a timeout
// the question is also halved, for a slow model). So do aiBadRow
// bad answers with no good one between them, so a model that only answers
// rubbish costs that many questions a round.

const (
	aiRetryMin = time.Minute
	aiRetry    = time.Hour
	aiAside    = 24 * time.Hour
	aiBadRow   = 10
)

// Why the model's work stopped (the admin's page words them).
const (
	StoppedAnswer      = "answer"      // it answers, but not usably
	StoppedNoAnswer    = "noAnswer"    // it does not answer
	StoppedLimit       = "limit"       // the provider's request limit
	StoppedKey         = "key"         // the key is missing or refused
	StoppedUnavailable = "unavailable" // anything else
)

func stoppedBy(err error) string {
	if channels.BatchFault(err) {
		return StoppedAnswer
	}
	kind, code := channels.ErrorInfo(err)
	switch {
	case errors.Is(err, channels.ErrChainEmpty):
		return StoppedUnavailable
	case kind == channels.ErrTimeout, kind == channels.ErrNetwork:
		return StoppedNoAnswer
	case code == 429:
		return StoppedLimit
	case code == 401, code == 403, kind == channels.ErrKey:
		return StoppedKey
	}
	return StoppedUnavailable
}

// aiJob is the state of one kind of question, in memory: a restart starts
// afresh.
type aiJob struct {
	mu      sync.Mutex
	running bool
	// again: a call came while a round ran; resumed: a resume did.
	again, resumed bool
	// fails in a row, the pause's end and why.
	fails   int
	until   time.Time
	stopped string
	// limit: the most items of a question an item is asked among (halved
	// by every bad answer it was in; none: no limit of its own).
	limit map[string]int
	// aside: until when an item the model cannot answer for is left out.
	aside map[string]time.Time
}

// begin takes the job for a round: false when one runs (it will go again)
// or the pause lasts.
func (j *aiJob) begin(now time.Time) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.running {
		j.again = true
		return false
	}
	if now.Before(j.until) {
		return false
	}
	j.running = true
	return true
}

// end gives the job back; true: go again.
func (j *aiJob) end() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	again := j.again
	j.running, j.again, j.resumed = false, false, false
	return again
}

// resume ends the pause.
func (j *aiJob) resume() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.fails, j.until, j.stopped = 0, time.Time{}, ""
	j.resumed = j.running
}

// retry ends the pause and forgets what was set aside or split.
func (j *aiJob) retry() {
	j.resume()
	j.mu.Lock()
	defer j.mu.Unlock()
	j.limit, j.aside = nil, nil
}

// due: a pause has ended and nothing asked since.
func (j *aiJob) due(now time.Time) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return !j.running && j.fails > 0 && !now.Before(j.until)
}

func (j *aiJob) state() (running bool, stopped string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.running, j.stopped
}

func (j *aiJob) isAside(key string, now time.Time) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return now.Before(j.aside[key])
}

func (j *aiJob) good(keys ...string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.fails, j.until, j.stopped = 0, time.Time{}, ""
	for _, k := range keys {
		delete(j.limit, k)
		delete(j.aside, k)
	}
}

func (j *aiJob) pause(now time.Time, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.resumed { // somebody asked to go on while this round ran
		j.again = true
		return
	}
	j.fails++
	d := aiRetry
	if j.fails <= 6 {
		d = min(aiRetryMin<<(j.fails-1), aiRetry)
	}
	j.until = now.Add(d)
	// every model sitting out says less than the failure that sat it out
	if j.stopped == "" || !errors.Is(err, channels.ErrChainEmpty) {
		j.stopped = stoppedBy(err)
	}
}

func (j *aiJob) setAside(key string, until time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.aside == nil {
		j.aside = map[string]time.Time{}
	}
	j.aside[key] = until
}

func (j *aiJob) narrow(keys []string, n int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.limit == nil {
		j.limit = map[string]int{}
	}
	for _, k := range keys {
		j.limit[k] = n
	}
}

// aiRound is one round of questions about items.
type aiRound[T any] struct {
	job  *aiJob
	now  func() time.Time
	what string // for the log
	key  func(T) string
	// weight of an item (nil: 1) and the most of one question.
	weight func(T) int
	max    int
	// calls: the most questions of the round (the rest waits).
	calls int
	// ask asks about a batch and returns how to keep the answers.
	ask func(context.Context, []T) (keep func() error, err error)
}

// batches cuts the items that are not set aside into questions: the ones
// never in a bad answer first, then by how far they were narrowed.
func (r aiRound[T]) batches(items []T) [][]T {
	type one struct {
		it    T
		limit int
	}
	now := r.now()
	var all []one
	r.job.mu.Lock()
	for _, it := range items {
		k := r.key(it)
		if now.Before(r.job.aside[k]) {
			continue
		}
		n := r.job.limit[k]
		if n == 0 {
			n = math.MaxInt
		}
		all = append(all, one{it, n})
	}
	r.job.mu.Unlock()
	slices.SortStableFunc(all, func(a, b one) int {
		switch {
		case a.limit > b.limit:
			return -1
		case a.limit < b.limit:
			return 1
		}
		return 0
	})
	var out [][]T
	var cur []T
	size, limit := 0, 0
	for _, x := range all {
		w := 1
		if r.weight != nil {
			w = r.weight(x.it)
		}
		if len(cur) > 0 && (x.limit != limit || len(cur) >= limit || size+w > r.max) {
			out, cur, size = append(out, cur), nil, 0
		}
		cur, size, limit = append(cur, x.it), size+w, x.limit
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func (r aiRound[T]) run(ctx context.Context, items []T) {
	queue := r.batches(items)
	if len(queue) == 0 {
		r.job.good() // nothing waits
		return
	}
	bad := 0
	for n := 0; n < r.calls && len(queue) > 0 && ctx.Err() == nil; n++ {
		part := queue[0]
		queue = queue[1:]
		keys := make([]string, len(part))
		for i, it := range part {
			keys[i] = r.key(it)
		}
		keep, err := r.ask(ctx, part)
		if err == nil {
			if err := keep(); err != nil {
				log.Printf("iptv: ai %s: not stored: %v", r.what, err)
				return
			}
			r.job.good(keys...)
			bad = 0
			continue
		}
		if ctx.Err() != nil {
			return
		}
		kind, code := channels.ErrorInfo(err)
		if code != 0 {
			kind = kind + " " + strconv.Itoa(code)
		}
		log.Printf("iptv: ai %s: a question about %d failed (model %s, %s): %s", r.what, len(part), channels.ErrorModel(err), kind,
			strings.Join(strings.Fields(err.Error()), " "))
		if !channels.BatchFault(err) {
			if kind == channels.ErrTimeout && len(part) > 1 {
				// perhaps too much for a slow model: less of it next time, after the others
				r.job.narrow(keys, (len(part)+1)/2)
			}
			r.job.pause(r.now(), err)
			return
		}
		if len(part) == 1 {
			r.job.setAside(keys[0], r.now().Add(aiAside))
		} else {
			h := (len(part) + 1) / 2
			r.job.narrow(keys, h)
			queue = append(queue, part[:h], part[h:])
		}
		if bad++; bad >= aiBadRow {
			r.job.pause(r.now(), err)
			return
		}
	}
}

// ResumeAI ends the pauses after a failure: the admin refreshed a source.
func (s *Service) ResumeAI() {
	s.ai.job.resume()
	s.variants.job.resume()
}

// RetryAI ends the pauses and asks again about what was set aside: the
// admin's «Повторить».
func (s *Service) RetryAI() {
	s.ai.job.retry()
	s.variants.job.retry()
}

// CategoryProgress is how far the channels' categories are.
type CategoryProgress struct {
	// Done of Total channels to ask about have an answer; Aside of the rest
	// the model could not answer for.
	Done, Total, Aside int
	// Stopped: why the work is paused (Stopped…; "": it is not).
	Stopped string
	Running bool
}

// CategoryProgress reports false when no model is there for the categories.
func (s *Service) CategoryProgress(ctx context.Context) (CategoryProgress, bool, error) {
	var p CategoryProgress
	if s.Model == nil || s.Model(ctx, channels.FeatureIPTVCategories, channels.TierLight) == nil {
		return p, false, nil
	}
	known, err := s.aiInfo(ctx)
	if err != nil {
		return p, false, err
	}
	todo, total, err := s.aiTodo(ctx, known)
	if err != nil {
		return p, false, err
	}
	p.Done, p.Total = total-len(todo), total
	now := s.now()
	for _, it := range todo {
		if s.ai.job.isAside(it.key, now) {
			p.Aside++
		}
	}
	p.Running, p.Stopped = s.ai.job.state()
	return p, true, nil
}
