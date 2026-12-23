package api

import (
	"net/http"
	"strconv"

	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/voclean"
)

// vocleanQueueMax is how many waiting files the queue names (More: the rest).
const vocleanQueueMax = 100

// vocleanLineView is GET /api/admin/voclean/queue. The rows are «Сейчас»'s
// (RunningJob): Mode is the work (voclean.WorkClean …), State of the one
// being worked on "held" while it stands still for a viewer.
type vocleanLineView struct {
	Now   *RunningJob  `json:"now,omitempty"`
	Queue []RunningJob `json:"queue"`
	More  int          `json:"more,omitempty"`
	// CheckedAt: when the library was last looked through (Unix ms; 0: not
	// since the start)
	CheckedAt int64 `json:"checkedAt,omitempty"`
}

// vocleanProgress fills how far the cleaning of item is and what is left.
func vocleanProgress(j *RunningJob, cur *voclean.Working, item int64) {
	if cur == nil || cur.ItemID != item {
		return
	}
	j.Mode = cur.Work
	if cur.Known {
		j.Percent, j.EtaSec = pct(cur.Percent), int(cur.Left.Seconds())
	}
}

func vocleanQueue(w http.ResponseWriter, r *http.Request, deps Deps) {
	s := runningSourcesOf(r.Context(), deps, userOf(r))
	cur, next := deps.Voclean.Line()
	out := vocleanLineView{Queue: []RunningJob{}, More: max(len(next)-vocleanQueueMax, 0)}
	if at := deps.Voclean.Checked(); !at.IsZero() {
		out.CheckedAt = at.UnixMilli()
	}
	row := func(q voclean.Queued) RunningJob {
		j := RunningJob{ID: vocleanRowID(q), Kind: heavy.Voclean, Mode: q.Work}
		s.named(r.Context(), &j, q.ItemID)
		j.Link = ""
		return j
	}
	if cur != nil {
		j := row(cur.Queued)
		j.StartedAt = cur.Since
		vocleanProgress(&j, cur, cur.ItemID)
		if s.heavy != nil && !vocleanWorks(s.heavy.Running()) {
			j.State, j.EtaSec = "held", 0
		}
		out.Now = &j
	}
	for _, q := range next[:min(len(next), vocleanQueueMax)] {
		out.Queue = append(out.Queue, row(q))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func vocleanRowID(q voclean.Queued) string {
	return heavy.Voclean + ":" + strconv.FormatInt(q.FileID, 10) + ":" + q.Work
}

func vocleanWorks(running []heavy.Running) bool {
	for _, r := range running {
		if r.Task == heavy.Voclean {
			return true
		}
	}
	return false
}
