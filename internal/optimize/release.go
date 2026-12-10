package optimize

import (
	"cmp"
	"context"
	"slices"
)

// Releaser lets go of library files that addons keep (an addon's ref on the
// file, its hold on the path, or its hold on another name of the same file:
// the "addon", "held" and "hardlink" reasons). internal/addons.FileReleaser
// is the one the server uses.
type Releaser interface {
	// Releasable reports, for each file (id → path), whether whatever keeps
	// it can be asked to let it go.
	Releasable(ctx context.Context, files map[int64]string) (map[int64]bool, error)
	// Release asks; a file that is not in the answer was let go.
	Release(ctx context.Context, files map[int64]string) (map[int64]ReleaseRefusal, error)
}

// ReleaseRefusal says why a file was not let go. Code is "kept" (nothing
// that keeps it can be asked), "refused" (Error is the addon's words),
// "failed" (the addon did not answer), or the skip reason of a file nothing
// of an addon keeps out of reach (it was not asked).
type ReleaseRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error,omitempty"`
}

// ReleaseRefused is a file of ReleaseFiles that was not let go, with why.
type ReleaseRefused struct {
	FileID int64 `json:"fileId"`
	ReleaseRefusal
}

// ReleaseResult is what ReleaseFiles did: how many files were let go, how
// many jobs that queued (a file let go that is still out of reach, or that
// Decide turns down, queues nothing), and the files that were not let go.
type ReleaseResult struct {
	Released int              `json:"released"`
	Queued   int              `json:"queued"`
	Refused  []ReleaseRefused `json:"refused"`
}

// releaseReasons are the reasons a file is out of reach because an addon
// keeps it: what Release can change.
var releaseReasons = []string{skipAddon, skipHeld, skipHardlink}

// forceReasons are the reasons a hand pick looks past: a file judged and
// left alone before ("tried") and a saving under the threshold. The
// suggestions' list marks these files Forcible.
var forceReasons = []string{skipTried, "not_worth"}

// markSkipped sets what can be done with each listed file: Releasable for a
// file an addon keeps that can be asked, Forcible for a file a hand pick
// takes.
func (s *Service) markSkipped(ctx context.Context, files []SkippedFile) error {
	held := map[int64]string{}
	for i := range files {
		f := &files[i]
		f.Forcible = slices.Contains(forceReasons, f.Reason)
		if slices.Contains(releaseReasons, f.Reason) {
			held[f.FileID] = ""
		}
	}
	if len(held) == 0 || s.Release == nil {
		return nil
	}
	paths, err := s.filePaths(ctx, held)
	if err != nil {
		return err
	}
	ok, err := s.Release.Releasable(ctx, paths)
	if err != nil {
		return err
	}
	for i := range files {
		files[i].Releasable = ok[files[i].FileID]
	}
	return nil
}

// filePaths fills the paths of the files (ids) from the library.
func (s *Service) filePaths(ctx context.Context, ids map[int64]string) (map[int64]string, error) {
	list := make([]int64, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, path FROM files WHERE id IN (SELECT value FROM json_each(?))`, jsonIDs(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]string, len(ids))
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}

// ReleaseFiles is «Отпустить»: the addons that keep the files are asked to
// let them go (a download leaves its list, the library keeps the file), and
// the files let go are queued as a hand pick with p (nil: the settings').
// A file nothing of an addon keeps is not asked: it is queued when it is
// eligible already, else refused with its skip reason.
func (s *Service) ReleaseFiles(ctx context.Context, ids []int64, p *Params) (ReleaseResult, error) {
	out := ReleaseResult{Refused: []ReleaseRefused{}}
	held := map[int64]string{}
	var queue []int64
	seen := map[int64]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		cand, reason, err := s.Checker.Check(ctx, id)
		if err != nil {
			return ReleaseResult{}, err
		}
		switch {
		case reason == "":
			queue = append(queue, id)
		case slices.Contains(releaseReasons, reason):
			held[id] = cand.Path
		default:
			out.Refused = append(out.Refused, ReleaseRefused{FileID: id, ReleaseRefusal: ReleaseRefusal{Code: reason}})
		}
	}
	if len(held) > 0 {
		refused := map[int64]ReleaseRefusal{}
		if s.Release == nil {
			for id := range held {
				refused[id] = ReleaseRefusal{Code: "kept"}
			}
		} else {
			var err error
			if refused, err = s.Release.Release(ctx, held); err != nil {
				return ReleaseResult{}, err
			}
		}
		for id := range held {
			if why, no := refused[id]; no {
				out.Refused = append(out.Refused, ReleaseRefused{FileID: id, ReleaseRefusal: why})
				continue
			}
			out.Released++
			queue = append(queue, id)
		}
		// what was let go is no longer what the list of left-out files says
		s.forgetSkipped()
	}
	slices.SortFunc(out.Refused, func(a, b ReleaseRefused) int { return cmp.Compare(a.FileID, b.FileID) })
	if len(queue) > 0 {
		slices.Sort(queue)
		n, err := s.Enqueue(ctx, Scope{FileIDs: queue, Manual: true}, p, "manual", false)
		if err != nil {
			return out, err
		}
		out.Queued = n
	}
	return out, nil
}
