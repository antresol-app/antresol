package disk

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func fakeDevs(m map[string]uint64) func(string) (uint64, error) {
	return func(p string) (uint64, error) {
		if d, ok := m[p]; ok {
			return d, nil
		}
		return 0, os.ErrNotExist
	}
}

func fakeStatfs(m map[string][2]int64) func(string) (int64, int64, error) {
	return func(p string) (int64, int64, error) {
		if v, ok := m[p]; ok {
			return v[0], v[1], nil
		}
		return 0, 0, errors.New("no such disk")
	}
}

func TestVolumesGroupFoldersByFileSystem(t *testing.T) {
	devs := fakeDevs(map[string]uint64{"/m/movies": 1, "/m/series": 1, "/n/music": 2, "/n/broken": 3})
	st := fakeStatfs(map[string][2]int64{"/m/movies": {1000, 400}, "/n/music": {500, 500}})
	got := volumes([]string{"/m/movies", "/m/series", "/n/music", "/gone", "/n/broken", "/m/movies/"}, devs, st)
	// a folder given twice is one; a missing folder and an unreadable disk are volumes that are away
	if len(got) != 4 {
		t.Fatalf("%d volumes, want 4: %+v", len(got), got)
	}
	if v := got[0]; v.Away || v.Total != 1000 || v.Used != 600 || len(v.Roots) != 2 || v.Roots[0] != "/m/movies" || v.Roots[1] != "/m/series" {
		t.Errorf("first: %+v", v)
	}
	if v := got[1]; v.Away || v.Total != 500 || v.Used != 0 || len(v.Roots) != 1 || v.Roots[0] != "/n/music" {
		t.Errorf("second: %+v", v)
	}
	for i, root := range []string{"/gone", "/n/broken"} {
		if v := got[2+i]; !v.Away || v.Total != 0 || len(v.Roots) != 1 || v.Roots[0] != root {
			t.Errorf("away %s: %+v", root, v)
		}
	}
}

func TestVolumesReadsTheRealDisk(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	got := Volumes([]string{a, b, filepath.Join(a, "missing")})
	if len(got) != 2 || got[0].Away || len(got[0].Roots) != 2 || got[0].Total <= 0 || got[0].Used < 0 || got[0].Used > got[0].Total {
		t.Fatalf("two folders of one disk: %+v", got)
	}
	if !got[1].Away || got[1].Roots[0] != filepath.Join(a, "missing") {
		t.Errorf("the folder that is not there is away: %+v", got[1])
	}
}

func TestVolumeOfTakesTheInnermostFolder(t *testing.T) {
	vols := []Volume{{Roots: []string{"/media", "/media/movies/"}}, {Roots: []string{"/media/movies/imported"}}}
	for _, c := range []struct {
		path string
		want int
	}{
		{"/media/movies/a.mkv", 0},
		{"/media/movies/imported/b.mkv", 1},
		{"/media/movies/imported", 1},
		{"/media/moviesX/c.mkv", 0}, // /media holds it; "/media/movies" is not its prefix as a folder
		{"/other/d.mkv", -1},
	} {
		if got := VolumeOf(vols, c.path); got != c.want {
			t.Errorf("%s: %d, want %d", c.path, got, c.want)
		}
	}
	if VolumeOf(nil, "/x") != -1 || vols[0].Holds("/") {
		t.Error("nothing holds what no folder is above")
	}
}
