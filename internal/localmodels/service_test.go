package localmodels

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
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
	if err := s.Delete(ctx); !errors.Is(err, ErrOn) {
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
	go func() { deleted <- s.Delete(ctx) }()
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

// slowCancel serves the model files; its first request hangs until it is
// cancelled, and returns some time after.
type slowCancel struct {
	mirror string
	first  atomic.Bool
}

func (s *slowCancel) RoundTrip(r *http.Request) (*http.Response, error) {
	if s.first.CompareAndSwap(false, true) {
		<-r.Context().Done()
		time.Sleep(300 * time.Millisecond)
		return nil, r.Context().Err()
	}
	data, err := os.ReadFile(filepath.Join(s.mirror, filepath.Base(r.URL.Path)))
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Header: http.Header{}}, nil
}

// Off and on again at once: the new download waits for the old one's end.
func TestOffThenOnAtOnce(t *testing.T) {
	ctx := context.Background()
	on := false
	s, mirror, _ := fix(t, fakeHelper{}, &on)
	tr := &slowCancel{mirror: mirror}
	s.Store.BaseURL, s.Store.Client = "http://models.test", &http.Client{Transport: tr}
	s.Start(ctx)
	if err := s.SetOn(ctx, true); err != nil {
		t.Fatal(err)
	}
	for !tr.first.Load() {
		time.Sleep(time.Millisecond)
	}
	for _, v := range []bool{false, true} {
		if err := s.SetOn(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	if st := s.Status(); st.State != "downloading" {
		t.Fatalf("%+v", st)
	}
	wait(t, s, "ready")
}

// Deleting does not wait for work that does not end: it says the models are
// in use. And it deletes nothing once they are on again.
func TestDeleteInUse(t *testing.T) {
	ctx := context.Background()
	on := false
	s, _, _ := fix(t, fakeHelper{}, &on)
	s.Start(ctx)
	if err := s.SetOn(ctx, true); err != nil {
		t.Fatal(err)
	}
	wait(t, s, "ready")
	_, done, ok := s.Use(ctx)
	if !ok {
		t.Fatal("no use")
	}
	if err := s.SetOn(ctx, false); err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- s.Delete(gone) }()
	select {
	case err := <-result:
		if !errors.Is(err, ErrInUse) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("delete hangs")
	}
	// switched on again while a delete waits
	go func() { result <- s.Delete(ctx) }()
	time.Sleep(50 * time.Millisecond)
	if err := s.SetOn(ctx, true); err != nil {
		t.Fatal(err)
	}
	done()
	if err := <-result; !errors.Is(err, ErrOn) {
		t.Fatalf("deleted under switched-on models: %v", err)
	}
	if !s.Ready() {
		t.Fatal("files gone")
	}
}
