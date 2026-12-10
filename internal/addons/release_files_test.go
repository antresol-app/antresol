package addons

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/library"
)

// releaseEnv: a download folder and a library folder on one disk, with
//   - linked: a library file that is a hard link of a download the addon
//     "tor" holds (key "ih1");
//   - reffed: a library file "tor" put its ref "ih2" on;
//   - other: a library file the addon "web" (no files.release) put a ref on;
//   - own: a library file with another name nobody holds;
//   - free: a library file nothing keeps.
type releaseEnv struct {
	r   *FileReleaser
	tg  *hookTarget
	ids map[string]int64
	// paths by name, as the files map Release takes
	files map[int64]string
}

func newReleaseEnv(t *testing.T, torScript string, torHooks []string) *releaseEnv {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dl, lib := filepath.Join(base, "dl"), filepath.Join(base, "lib")
	for _, d := range []string{filepath.Join(dl, "pack"), lib, filepath.Join(base, "mine")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string) {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dl, "pack", "a.mkv"))
	if err := os.Link(filepath.Join(dl, "pack", "a.mkv"), filepath.Join(lib, "linked.mkv")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(base, "mine", "own.mkv"))
	if err := os.Link(filepath.Join(base, "mine", "own.mkv"), filepath.Join(lib, "own.mkv")); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"reffed", "other", "free"} {
		write(filepath.Join(lib, n+".mkv"))
	}

	h, tg := newHooks(t)
	hookAddon(t, tg, "tor", torScript, torHooks, true)
	hookAddon(t, tg, "web", `{}`, []string{"files.plan", "files.pause"}, true)
	d := openTestDB(t)
	repo := library.NewRepo(d)
	ctx := context.Background()
	e := &releaseEnv{tg: tg, ids: map[string]int64{}, files: map[int64]string{}}
	for _, n := range []string{"linked", "reffed", "other", "own", "free"} {
		p := filepath.Join(lib, n+".mkv")
		if _, err := repo.UpsertMovie(ctx, library.MovieInput{Title: n, Year: 2000, File: library.FileInput{Path: p, Size: 1}}); err != nil {
			t.Fatal(err)
		}
		f, err := repo.FileByPath(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		e.ids[n] = f.ID
		e.files[f.ID] = p
	}
	refs := &RefStore{DB: d}
	if _, err := refs.Bind(ctx, "tor", "ih2", []string{filepath.Join(lib, "reffed.mkv")}); err != nil {
		t.Fatal(err)
	}
	if _, err := refs.Bind(ctx, "web", "w1", []string{filepath.Join(lib, "other.mkv")}); err != nil {
		t.Fatal(err)
	}
	holds := &Holds{Refs: refs, Hooks: h, Roots: []string{dl, lib}}
	if err := holds.Put(ctx, "tor", []addonkit.Hold{{Key: "ih1", Root: filepath.Join(dl, "pack"), Active: true,
		Files: []addonkit.HoldFile{{Path: filepath.Join(dl, "pack", "a.mkv"), Size: 1, Selected: true}}}}); err != nil {
		t.Fatal(err)
	}
	e.r = &FileReleaser{Refs: refs, Holds: holds, Hooks: h}
	return e
}

func (e *releaseEnv) id(n string) int64 { return e.ids[n] }

func TestFileReleaser_Releasable(t *testing.T) {
	e := newReleaseEnv(t, `{}`, []string{"files.plan", "files.pause", "files.release"})
	got, err := e.r.Releasable(context.Background(), e.files)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]bool{e.id("linked"): true, e.id("reffed"): true, e.id("other"): false, e.id("own"): false, e.id("free"): false}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("releasable = %v, want %v", got, want)
	}
}

// An addon that does not declare files.release keeps its files.
func TestFileReleaser_NotDeclared(t *testing.T) {
	e := newReleaseEnv(t, `{}`, []string{"files.plan", "files.pause"})
	got, err := e.r.Releasable(context.Background(), e.files)
	if err != nil {
		t.Fatal(err)
	}
	if got[e.id("linked")] || got[e.id("reffed")] {
		t.Fatalf("releasable = %v", got)
	}
}

func TestFileReleaser_Release(t *testing.T) {
	e := newReleaseEnv(t, `{"files.release": {"body": {"keys": ["ih1"], "refs": [], "refused": [{"ref": "ih2", "error": "Торрент ещё не загружен\u0007"}]}}}`,
		[]string{"files.plan", "files.pause", "files.release"})
	got, err := e.r.Release(context.Background(), e.files)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]FileRefusal{
		e.id("reffed"): {Code: ReleaseRefused, Error: "Торрент ещё не загружен"},
		e.id("other"):  {Code: ReleaseKept},
		e.id("own"):    {Code: ReleaseKept},
		e.id("free"):   {Code: ReleaseKept},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("refused = %v, want %v", got, want)
	}
	// one call, to the addon that answers, with its key and its ref
	cs := calls(t, e.tg, "tor")
	if len(cs) != 1 || cs[0].Name != "files.release" {
		t.Fatalf("calls = %+v", cs)
	}
	var body addonkit.FilesRelease
	if err := json.Unmarshal(cs[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(body.Keys, []string{"ih1"}) || !slices.Equal(body.Refs, []string{"ih2"}) {
		t.Fatalf("body = %+v", body)
	}
	if cs := calls(t, e.tg, "web"); len(cs) != 0 {
		t.Fatalf("the addon without files.release was called: %+v", cs)
	}
}

// What the answer does not name was not let go; an addon that fails or
// refuses the whole call keeps everything it was asked about.
func TestFileReleaser_ReleaseFailures(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		want         FileRefusal
	}{
		{"unnamed", `{"files.release": {"body": {"keys": [], "refs": []}}}`, FileRefusal{Code: ReleaseFailed}},
		{"failed", `{"files.release": {"status": 500}}`, FileRefusal{Code: ReleaseFailed}},
		{"refused", `{"files.release": {"status": 409, "body": {"error": "Нельзя"}}}`, FileRefusal{Code: ReleaseRefused, Error: "Нельзя"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newReleaseEnv(t, tc.script, []string{"files.plan", "files.pause", "files.release"})
			files := map[int64]string{e.id("linked"): e.files[e.id("linked")], e.id("reffed"): e.files[e.id("reffed")]}
			got, err := e.r.Release(context.Background(), files)
			if err != nil {
				t.Fatal(err)
			}
			if got[e.id("linked")] != tc.want || got[e.id("reffed")] != tc.want {
				t.Fatalf("refused = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFilesReleaseHookKnown(t *testing.T) {
	if !knownHook("files.release") {
		t.Fatal("files.release is not a known hook")
	}
	if got := HookTimeout("files.release"); got.Seconds() != 60 {
		t.Fatalf("timeout = %v", got)
	}
}
