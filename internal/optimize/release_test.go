package optimize

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// fakeReleaser lets go of the files it is told to: it drops the addon's ref
// and the other name of a linked file, as an addon's release does.
type fakeReleaser struct {
	x       *svcFx
	can     map[int64]bool
	refuse  map[int64]ReleaseRefusal
	unlink  map[int64]string // the other name of a linked file
	asked   []int64
	checked []int64
}

func (f *fakeReleaser) Releasable(_ context.Context, files map[int64]string) (map[int64]bool, error) {
	out := map[int64]bool{}
	for id := range files {
		f.checked = append(f.checked, id)
		out[id] = f.can[id]
	}
	return out, nil
}

func (f *fakeReleaser) Release(_ context.Context, files map[int64]string) (map[int64]ReleaseRefusal, error) {
	out := map[int64]ReleaseRefusal{}
	for _, id := range slices.Sorted(maps.Keys(files)) {
		f.asked = append(f.asked, id)
		if why, no := f.refuse[id]; no {
			out[id] = why
			continue
		}
		f.x.exec(`DELETE FROM addon_file_refs WHERE file_id=?`, id)
		if p := f.unlink[id]; p != "" {
			if err := os.Remove(p); err != nil {
				f.x.t.Fatal(err)
			}
		}
	}
	return out, nil
}

// The list of left-out files says what can be done with each: let go (an
// addon keeps it and can be asked), or forced (a hand pick takes it).
func TestSkippedMarksReleasableAndForcible(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	why, _ := x.libraryOfReasons()
	rel := &fakeReleaser{x: x, can: map[int64]bool{why["addon"]: true}}
	x.svc.Release = rel

	all := x.skipped(nil, 0)
	for _, f := range all.Files {
		wantRel := f.FileID == why["addon"]
		wantForce := f.Reason == "tried" || f.Reason == "not_worth"
		if f.Releasable != wantRel || f.Forcible != wantForce {
			t.Errorf("%s (%d): releasable %v forcible %v", f.Reason, f.FileID, f.Releasable, f.Forcible)
		}
	}
	// only the files an addon keeps are asked about
	if got := slices.Sorted(slices.Values(rel.checked)); !slices.Equal(got, []int64{why["addon"], why["hardlink"]}) {
		t.Errorf("asked about %v", got)
	}
}

// «Отпустить»: what an addon lets go is queued as a hand pick; a refusal
// and a file no addon keeps say why; an eligible file is queued as it is.
func TestReleaseFilesLetsGoAndQueues(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	ctx := context.Background()
	reffed, _ := x.video("reffed.mkv", 9*gib, 2*time.Hour)
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'tor', 'ih1')`, reffed)
	linked, p := x.video("linked.mkv", 7*gib, 2*time.Hour)
	other := filepath.Join(x.dir, "download-copy.mkv")
	if err := os.Link(p, other); err != nil {
		t.Fatal(err)
	}
	kept, _ := x.video("kept.mkv", 6*gib, 2*time.Hour)
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'tor', 'ih2')`, kept)
	free, _ := x.video("free.mkv", 5*gib, 2*time.Hour)
	unprobed, _ := x.movie("unprobed.mkv")
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'tor', 'ih3')`, unprobed)
	ts, _ := x.movie("show.ts")

	rel := &fakeReleaser{x: x, unlink: map[int64]string{linked: other},
		refuse: map[int64]ReleaseRefusal{kept: {Code: "refused", Error: "Не отпускать"}}}
	x.svc.Release = rel
	got, err := x.svc.ReleaseFiles(ctx, []int64{reffed, linked, kept, free, unprobed, ts, reffed}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rel.asked, []int64{reffed, linked, kept, unprobed}) {
		t.Errorf("asked %v", rel.asked)
	}
	// reffed, linked and free are queued; unprobed was let go but there is
	// nothing to judge it by yet
	if got.Released != 3 || got.Queued != 3 {
		t.Errorf("released %d queued %d", got.Released, got.Queued)
	}
	want := []ReleaseRefused{
		{FileID: kept, ReleaseRefusal: ReleaseRefusal{Code: "refused", Error: "Не отпускать"}},
		{FileID: ts, ReleaseRefusal: ReleaseRefusal{Code: skipTransport}},
	}
	if !slices.Equal(got.Refused, want) {
		t.Errorf("refused %+v, want %+v", got.Refused, want)
	}
	jobs, err := x.svc.Store.InState(ctx, StateQueued)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, j := range jobs {
		ids = append(ids, j.FileID)
		if j.Source != "manual" {
			t.Errorf("job %d source %q", j.ID, j.Source)
		}
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []int64{reffed, linked, free}) {
		t.Errorf("queued %v", ids)
	}
}

// Without a releaser (no addons) a kept file stays kept.
func TestReleaseFilesWithoutAddons(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	reffed, _ := x.video("reffed.mkv", 9*gib, 2*time.Hour)
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'tor', 'ih1')`, reffed)
	got, err := x.svc.ReleaseFiles(context.Background(), []int64{reffed}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Released != 0 || got.Queued != 0 || len(got.Refused) != 1 || got.Refused[0].Code != "kept" {
		t.Errorf("got %+v", got)
	}
}
