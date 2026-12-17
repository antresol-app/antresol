package optimize

import (
	"context"
	"time"

	"github.com/antresol-app/antresol/internal/disk"
	"github.com/antresol-app/antresol/internal/library"
)

// DiskSavings is one disk of the library and what compression gave back on
// it. Saved is what the finished jobs of the files that are now in the
// folders on this disk saved, never cut to the room there is: Used and Saved
// may add up to more than Total (the disk would have been over full without
// compression), which the reader of the numbers caps.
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
// for real), for good: it is the history, whatever became of the files since.
// A disk's Saved counts only the jobs whose file is still in the library, put
// on the disk whose folder holds the file's current path; a file that is gone,
// or lies under no folder, or under the folder of a disk that is away, is on
// no disk. Pending is the same saving of the jobs whose original is still
// kept, PendingDate when the first of those originals may go and
// PendingLastDate when the last may. Days is the last 30 days, the oldest
// first, with what the jobs that finished on each saved (DaySavings).
type Savings struct {
	Disks           []DiskSavings `json:"disks"`
	Saved           int64         `json:"saved"`
	Pending         int64         `json:"pending"`
	PendingDate     *time.Time    `json:"pendingDate"`
	PendingLastDate *time.Time    `json:"pendingLastDate"`
	Files           int           `json:"files"`
	SavedLast30Days int64         `json:"savedLast30Days"`
	Days            []DaySaving   `json:"days"`
	// Library is the whole library's size: now, before compression and
	// after the kept originals go.
	Library LibrarySize `json:"library"`
}

// LibrarySize is the library's size as compression changed it. Bytes is
// what its files take now; Kept the originals still kept beside them (the
// disk holds both until the purge); Before what the files took before they
// were compressed (Bytes and the saving of every finished job whose file is
// still in the library). After the purge the library takes Bytes.
type LibrarySize struct {
	Bytes  int64 `json:"bytes"`
	Kept   int64 `json:"kept"`
	Before int64 `json:"before"`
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
	tot, freed, err := s.Store.Snapshot(ctx)
	if err != nil {
		return Savings{}, err
	}
	// every folder is matched, those of a disk that is away too: what lies
	// under one of them is never put on another disk's bar
	vols := s.volumes()
	out := Savings{Disks: []DiskSavings{}, Pending: tot.PendingSaving, PendingDate: tot.NextPurge, PendingLastDate: tot.LastPurge, Files: tot.Files}
	bar := make([]int, len(vols)) // a volume's place among the bars, -1: none
	for i, v := range vols {
		bar[i] = -1
		if !v.Away {
			bar[i] = len(out.Disks)
			out.Disks = append(out.Disks, DiskSavings{Roots: v.Roots, Total: v.Total, Used: v.Used, Free: max(v.Total-v.Used, 0)})
		}
	}
	since := s.now().AddDate(0, 0, -30)
	for _, f := range freed {
		out.Saved += f.Bytes
		if f.At.After(since) {
			out.SavedLast30Days += f.Bytes
		}
		if !f.Present {
			continue
		}
		if v := disk.VolumeOf(vols, f.Path); v >= 0 && bar[v] >= 0 {
			out.Disks[bar[v]].Saved += f.Bytes
		}
	}
	if out.Days, err = s.Store.DaySavings(ctx, s.now()); err != nil {
		return Savings{}, err
	}
	lib, err := s.Store.LibraryBytes(ctx)
	if err != nil {
		return Savings{}, err
	}
	var present int64
	for _, f := range freed {
		if f.Present {
			present += f.Bytes
		}
	}
	out.Library = LibrarySize{Bytes: lib, Kept: max(tot.PendingOriginals, 0), Before: lib + max(present, 0) + max(tot.PendingSaving, 0)}
	out.Saved = max(out.Saved, 0)
	out.SavedLast30Days = max(out.SavedLast30Days, 0)
	for i := range out.Disks {
		out.Disks[i].Saved = max(out.Disks[i].Saved, 0)
	}
	return out, nil
}
