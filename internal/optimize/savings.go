package optimize

import (
	"context"
	"time"

	"github.com/antresol-app/antresol/internal/disk"
	"github.com/antresol-app/antresol/internal/library"
)

// DiskSavings is one disk of the library and what compression gave back on
// it. Saved is what the finished jobs of the folders on this disk saved, never
// cut to the room there is: Used and Saved may add up to more than Total (the
// disk would have been over full without compression), which the reader of
// the numbers caps.
type DiskSavings struct {
	// Roots are the library folders on the disk.
	Roots []string `json:"roots"`
	Total int64    `json:"total"`
	Used  int64    `json:"used"`
	Free  int64    `json:"free"`
	Saved int64    `json:"saved"`
}

// Savings is GET /api/admin/optimize/savings: what compression gave back.
// Saved counts the finished jobs whose original is gone (the space is free
// for real); Pending is the same saving of the jobs whose original is still
// kept, PendingDate when the first of those originals may go and
// PendingLastDate when the last may. A saving is
// put on the disk that holds its file's folder; with one disk, on that disk.
type Savings struct {
	Disks           []DiskSavings `json:"disks"`
	Saved           int64         `json:"saved"`
	Pending         int64         `json:"pending"`
	PendingDate     *time.Time    `json:"pendingDate"`
	PendingLastDate *time.Time    `json:"pendingLastDate"`
	Files           int           `json:"files"`
	SavedLast30Days int64         `json:"savedLast30Days"`
}

// optimizedKinds are the library folders the optimizer re-encodes in: videos
// and music. A disk that holds only books is not part of its picture.
var optimizedKinds = []string{library.KindFolderMovies, library.KindFolderSeries, library.KindFolderMusic}

// volumes are the disks of the folders the optimizer works in.
func (s *Service) volumes() []disk.Volume {
	if s.Volumes != nil {
		return s.Volumes()
	}
	if s.Scanner == nil {
		return nil
	}
	var roots []string
	for _, k := range optimizedKinds {
		roots = append(roots, s.Scanner.Roots(k)...)
	}
	return disk.Volumes(roots)
}

// Savings sums up what compression has given back, in all and per disk.
func (s *Service) Savings(ctx context.Context) (Savings, error) {
	tot, err := s.Store.Totals(ctx)
	if err != nil {
		return Savings{}, err
	}
	freed, err := s.Store.FreedJobs(ctx)
	if err != nil {
		return Savings{}, err
	}
	vols := s.volumes()
	out := Savings{Disks: make([]DiskSavings, len(vols)), Pending: tot.PendingSaving, PendingDate: tot.NextPurge, PendingLastDate: tot.LastPurge, Files: tot.Files}
	for i, v := range vols {
		out.Disks[i] = DiskSavings{Roots: v.Roots, Total: v.Total, Used: v.Used, Free: max(v.Total-v.Used, 0)}
	}
	since := s.now().AddDate(0, 0, -30)
	for _, f := range freed {
		out.Saved += f.Bytes
		if f.At.After(since) {
			out.SavedLast30Days += f.Bytes
		}
		at := disk.VolumeOf(vols, f.Path)
		if len(vols) == 1 {
			at = 0
		}
		if at >= 0 {
			out.Disks[at].Saved += f.Bytes
		}
	}
	out.Saved = max(out.Saved, 0)
	out.SavedLast30Days = max(out.SavedLast30Days, 0)
	for i := range out.Disks {
		out.Disks[i].Saved = max(out.Disks[i].Saved, 0)
	}
	return out, nil
}
