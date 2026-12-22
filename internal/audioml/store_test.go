package audioml

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var content = bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB

func testModel(url string) Model {
	sum := sha256.Sum256(content)
	return Model{ID: "test", Files: []File{{Name: "m.onnx", URL: url + "/m.onnx", Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}}}
}

// source serves content; how changes one request's answer.
type source struct {
	mu     sync.Mutex
	ranges []string
	cut    int  // the next answer breaks off after this many bytes
	whole  bool // Range is ignored
	body   []byte
}

func (s *source) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	cut, whole, body := s.cut, s.whole, s.body
	s.cut = 0
	s.ranges = append(s.ranges, r.Header.Get("Range"))
	s.mu.Unlock()
	if body == nil {
		body = content
	}
	from := 0
	if h := r.Header.Get("Range"); h != "" && !whole {
		from, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(h, "bytes="), "-"))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(body)-1, len(body)))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)-from))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
	if cut > 0 {
		w.Write(body[from : from+cut])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	w.Write(body[from:])
}

func setup(t *testing.T) (*source, Model, *Store) {
	src := &source{}
	srv := httptest.NewServer(src)
	t.Cleanup(srv.Close)
	return src, testModel(srv.URL), &Store{Dir: filepath.Join(t.TempDir(), "models")}
}

func ready(t *testing.T, s *Store, m Model) {
	t.Helper()
	paths, err := s.Paths(m)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(paths[0])
	if !bytes.Equal(got, content) {
		t.Fatal("wrong content")
	}
	if st := s.Status(m); st.State != Ready || st.Done != m.Size() {
		t.Fatalf("status %+v", st)
	}
	if _, err := os.Stat(paths[0] + ".part"); !os.IsNotExist(err) {
		t.Fatal("part left behind")
	}
}

func TestStoreDownloadsOnlyWhenAsked(t *testing.T) {
	src, m, s := setup(t)
	if st := s.Status(m); st.State != Absent || st.Total != m.Size() {
		t.Fatalf("%+v", st)
	}
	if _, err := s.Paths(m); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	if len(src.ranges) != 0 {
		t.Fatal("asked the source")
	}
	if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
		t.Fatal("made the directory")
	}
	if err := s.Download(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	ready(t, s, m)
	// again: nothing to fetch
	if err := s.Download(context.Background(), m); err != nil || len(src.ranges) != 1 {
		t.Fatal(err, src.ranges)
	}
	if err := s.Remove(m); err != nil || s.Status(m).State != Absent {
		t.Fatal(err)
	}
}

func TestStoreInterruptedResumes(t *testing.T) {
	src, m, s := setup(t)
	src.cut = 1000
	if err := s.Download(context.Background(), m); err == nil {
		t.Fatal("a cut download passed")
	}
	if st := s.Status(m); st.State != Failed || st.Err == nil {
		t.Fatalf("%+v", st)
	}
	if _, err := s.Paths(m); !errors.Is(err, ErrNotReady) {
		t.Fatal("a partial file counts as the model")
	}
	if err := s.Download(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	ready(t, s, m)
	if src.ranges[1] != "bytes=1000-" {
		t.Fatalf("ranges %q", src.ranges)
	}
}

func TestStoreSourceWithoutRange(t *testing.T) {
	src, m, s := setup(t)
	os.MkdirAll(s.Dir, 0o755)
	os.WriteFile(filepath.Join(s.Dir, "m.onnx.part"), []byte("garbage"), 0o644)
	src.whole = true
	if err := s.Download(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	ready(t, s, m)
}

func TestStoreDamagedPartStartsOver(t *testing.T) {
	src, m, s := setup(t)
	os.MkdirAll(s.Dir, 0o755)
	os.WriteFile(filepath.Join(s.Dir, "m.onnx.part"), []byte("garbage"), 0o644)
	if err := s.Download(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	ready(t, s, m)
	if len(src.ranges) != 2 || src.ranges[1] != "" {
		t.Fatalf("ranges %q", src.ranges)
	}
}

func TestStoreBadHashAndSize(t *testing.T) {
	src, m, s := setup(t)
	for _, body := range [][]byte{bytes.Repeat([]byte("x"), len(content)), append(bytes.Clone(content), 'x')} {
		src.body = body
		if err := s.Download(context.Background(), m); !errors.Is(err, ErrChecksum) {
			t.Fatal(err)
		}
		if left, _ := os.ReadDir(s.Dir); len(left) != 0 {
			t.Fatal("kept", left[0].Name())
		}
		if s.Status(m).State != Failed {
			t.Fatal(s.Status(m))
		}
	}
}

func TestStoreBaseURL(t *testing.T) {
	_, m, s := setup(t)
	m.Files[0].URL = "http://127.0.0.1:1/unreachable"
	mirror := t.TempDir()
	os.WriteFile(filepath.Join(mirror, "m.onnx"), content, 0o644)
	s.BaseURL = "file://" + filepath.ToSlash(mirror)
	if err := s.Download(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	ready(t, s, m)
	s.Remove(m)
	srv := httptest.NewServer(http.FileServer(http.Dir(mirror)))
	defer srv.Close()
	s.BaseURL = srv.URL + "/"
	if err := s.Download(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	ready(t, s, m)
}

func TestStoreProgressCancelAndStall(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		io.Copy(w, bytes.NewReader(content[:4096]))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	m := testModel(srv.URL)
	s := &Store{Dir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Download(ctx, m) }()
	wait(t, "progress", func() bool { st := s.Status(m); return st.State == Downloading && st.Done == 4096 })
	if err := s.Download(context.Background(), m); !errors.Is(err, ErrDownloading) {
		t.Fatal(err)
	}
	if err := s.Remove(m); !errors.Is(err, ErrDownloading) {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if st := s.Status(m); st.State != Absent {
		t.Fatalf("after cancel %+v", st)
	}
	if fi, err := os.Stat(filepath.Join(s.Dir, "m.onnx.part")); err != nil || fi.Size() != 4096 {
		t.Fatal("the part is not kept", err)
	}
	os.Remove(filepath.Join(s.Dir, "m.onnx.part"))
	s.Stall = 100 * time.Millisecond
	if err := s.Download(context.Background(), m); err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatal(err)
	}
}

func TestPinnedModels(t *testing.T) {
	// the speech export comes from its maker's own repository
	if u := SpeechModel.Files[0].URL; !strings.HasPrefix(u, "https://huggingface.co/rostrumstudios/bandit-v2/resolve/45ebc82c605dd67b730a357ff0917cf1add6e2a6/") {
		t.Error("speech model from", u)
	}
	for _, m := range []Model{SpeechModel, LanguageModel} {
		if m.ID == "" || m.License == "" || m.Attribution == "" {
			t.Error(m.ID, "undescribed")
		}
		for _, f := range m.Files {
			if len(f.SHA256) != 64 || f.Size <= 0 || !strings.HasPrefix(f.URL, "https://huggingface.co/") || strings.Contains(f.URL, "/resolve/main/") {
				t.Error(m.ID, f.Name, "not pinned")
			}
		}
	}
}
