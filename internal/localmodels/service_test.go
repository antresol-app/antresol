package localmodels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audioml"
)

type fakeHelper struct{ check error }

func (f fakeHelper) Check(context.Context) error { return f.check }
func (f fakeHelper) Speech(context.Context, string, io.Reader, io.Writer, audioml.Options) error {
	return nil
}
func (f fakeHelper) Languages(context.Context, string, string, [][]float32, audioml.Options) ([]audioml.Guess, error) {
	return nil, nil
}

// fix is a service over two small "models" served from a directory.
func fix(t *testing.T, h Helper, on *bool) (*Service, string, chan struct{}) {
	t.Helper()
	mirror := t.TempDir()
	var list []audioml.Model
	for _, name := range []string{"speech.onnx", "lang.onnx"} {
		data := []byte("model " + name)
		sum := sha256.Sum256(data)
		list = append(list, audioml.Model{ID: name, Files: []audioml.File{{Name: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}}})
		if err := os.WriteFile(filepath.Join(mirror, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	changed := make(chan struct{}, 16)
	s := &Service{Store: &audioml.Store{Dir: filepath.Join(t.TempDir(), "m"), BaseURL: "file://" + mirror}, Helper: h, Models: list,
		Load:    func(context.Context) bool { return *on },
		Save:    func(_ context.Context, v bool) error { *on = v; return nil },
		Changed: func() { changed <- struct{}{} },
	}
	return s, mirror, changed
}

func wait(t *testing.T, s *Service, state string) Status {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		st := s.Status()
		if st.State == state {
			return st
		}
		if time.Now().After(end) {
			t.Fatalf("state %q, want %q: %+v", st.State, state, st)
		}
	}
}

func TestSwitchDownloadsAndTakesBack(t *testing.T) {
	ctx := context.Background()
	on := false
	s, _, changed := fix(t, fakeHelper{}, &on)
	s.Start(ctx)
	if st := s.Status(); st.On || st.State != "absent" || st.Total == 0 || st.Stored != 0 || s.Ready() {
		t.Fatalf("off by default: %+v", st)
	}
	if err := s.SetOn(ctx, true); err != nil {
		t.Fatal(err)
	}
	st := wait(t, s, "ready")
	if !on || !st.On || st.Done != st.Total || st.Stored != st.Total || !s.Ready() {
		t.Fatalf("on: %+v", st)
	}
	<-changed
	if err := s.Delete(); !errors.Is(err, ErrOn) {
		t.Fatalf("deleted while on: %v", err)
	}
	use, done, ok := s.Use(ctx)
	if !ok || use.Err() != nil {
		t.Fatal("no use")
	}
	if err := s.SetOn(ctx, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-use.Done():
	case <-time.After(time.Second):
		t.Fatal("switching off did not end the work")
	}
	if _, _, ok := s.Use(ctx); ok || s.Ready() {
		t.Fatal("used while off")
	}
	if st := s.Status(); st.Stored == 0 || st.State != "ready" {
		t.Fatalf("the files are kept: %+v", st)
	}
	deleted := make(chan error)
	go func() { deleted <- s.Delete() }()
	select {
	case <-deleted:
		t.Fatal("deleted under the work using them")
	case <-time.After(50 * time.Millisecond):
	}
	done()
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.Stored != 0 || st.State != "absent" {
		t.Fatalf("after deleting: %+v", st)
	}
}

func TestFailedDownloadIsRetriedAndResumedAtStart(t *testing.T) {
	ctx := context.Background()
	on := false
	s, mirror, _ := fix(t, fakeHelper{}, &on)
	lang := filepath.Join(mirror, "lang.onnx")
	data, _ := os.ReadFile(lang)
	os.Remove(lang)
	s.Start(ctx)
	if err := s.SetOn(ctx, true); err != nil {
		t.Fatal(err)
	}
	if st := wait(t, s, "failed"); st.Error == "" || s.Ready() {
		t.Fatalf("%+v", st)
	}
	if err := os.WriteFile(lang, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOn(ctx, true); err != nil { // «Повторить»
		t.Fatal(err)
	}
	wait(t, s, "ready")

	// a restart with the switch on takes the download up
	os.Remove(filepath.Join(s.Store.Dir, "lang.onnx"))
	next := &Service{Store: &audioml.Store{Dir: s.Store.Dir, BaseURL: s.Store.BaseURL}, Helper: fakeHelper{}, Models: s.Models, Load: s.Load, Save: s.Save}
	next.Start(ctx)
	wait(t, next, "ready")
}

func TestWithoutHelper(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		h       Helper
		problem string
	}{{nil, ProblemNoHelper}, {fakeHelper{check: audioml.ErrNoRuntime}, ProblemNoRuntime}} {
		on := true // left on by an image that had one
		s, _, _ := fix(t, c.h, &on)
		s.Start(ctx)
		if st := s.Status(); st.Problem != c.problem || s.Ready() || st.State != "absent" {
			t.Fatalf("%+v", st)
		}
		if err := s.SetOn(ctx, true); !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		if err := s.SetOn(ctx, false); err != nil || on {
			t.Fatal(err, on)
		}
	}
}
