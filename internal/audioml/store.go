package audioml

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/version"
)

// State of a model in the store.
type State string

const (
	Absent      State = "absent"
	Downloading State = "downloading"
	Ready       State = "ready"
	Failed      State = "failed" // the last download failed; ask again to retry
)

// Status of a model. Done and Total are bytes.
type Status struct {
	State       State
	Done, Total int64
	Err         error // of a Failed state
}

var (
	// ErrNotReady: the model is not downloaded.
	ErrNotReady = errors.New("audioml: model not downloaded")
	// ErrDownloading: a download of this model is already running.
	ErrDownloading = errors.New("audioml: model is being downloaded")
	// ErrChecksum: what arrived is not the pinned file.
	ErrChecksum = errors.New("audioml: downloaded file does not match its checksum")
)

// Store keeps the model files in a directory (the server's data dir,
// "models/audio"). It downloads nothing by itself: only Download does. A
// file is under its own name only once its size and checksum were verified;
// until then it is Name+".part", which a later Download resumes.
type Store struct {
	Dir string
	// BaseURL, when set, replaces the upstream addresses: each file is
	// BaseURL/File.Name. http(s), or file:///dir to install offline.
	BaseURL string
	// Client: nil is a client of its own.
	Client *http.Client
	// Stall ends a download that received nothing for this long (0: 2 min).
	Stall time.Duration

	mu   sync.Mutex
	runs map[string]*Status // by Model.ID: downloading, or failed
}

// Status reports the model's state without reading its files' contents.
func (s *Store) Status(m Model) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.runs[m.ID]; st != nil && st.State == Downloading {
		return *st
	}
	if _, err := s.Paths(m); err == nil {
		return Status{State: Ready, Done: m.Size(), Total: m.Size()}
	}
	if st := s.runs[m.ID]; st != nil {
		return *st
	}
	return Status{State: Absent, Total: m.Size()}
}

// Paths are the model's files in m.Files' order; ErrNotReady when one is
// missing.
func (s *Store) Paths(m Model) ([]string, error) {
	var out []string
	for _, f := range m.Files {
		p := filepath.Join(s.Dir, f.Name)
		if st, err := os.Stat(p); err != nil || st.Size() != f.Size {
			return nil, ErrNotReady
		}
		out = append(out, p)
	}
	return out, nil
}

// Remove deletes the model's files, finished or not.
func (s *Store) Remove(m Model) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.runs[m.ID]; st != nil && st.State == Downloading {
		return ErrDownloading
	}
	delete(s.runs, m.ID)
	for _, f := range m.Files {
		for _, p := range []string{filepath.Join(s.Dir, f.Name), filepath.Join(s.Dir, f.Name+".part")} {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// Download fetches the files of m that are missing and verifies them. It
// blocks until done; Status shows the progress meanwhile. Cancelling ctx
// keeps what arrived for the next Download.
func (s *Store) Download(ctx context.Context, m Model) error {
	s.mu.Lock()
	if st := s.runs[m.ID]; st != nil && st.State == Downloading {
		s.mu.Unlock()
		return ErrDownloading
	}
	if s.runs == nil {
		s.runs = map[string]*Status{}
	}
	st := &Status{State: Downloading, Total: m.Size()}
	s.runs[m.ID] = st
	s.mu.Unlock()

	err := s.download(ctx, m, st)

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil || errors.Is(err, context.Canceled):
		delete(s.runs, m.ID)
	default:
		st.State, st.Err = Failed, err
	}
	return err
}

func (s *Store) progress(st *Status, done int64) {
	s.mu.Lock()
	st.Done = done
	s.mu.Unlock()
}

func (s *Store) download(ctx context.Context, m Model, st *Status) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	var before int64 // bytes of the files already done
	for _, f := range m.Files {
		if f.Name != filepath.Base(f.Name) || f.Size <= 0 || len(f.SHA256) != 2*sha256.Size {
			return fmt.Errorf("audioml: model %s: file %q is not pinned", m.ID, f.Name)
		}
		final := filepath.Join(s.Dir, f.Name)
		if sum, n, err := hashFile(final); err != nil || n != f.Size || sum != f.SHA256 {
			resumed, err := s.fetch(ctx, f, final, st, before)
			// a damaged part resumed onto: once more from nothing
			if errors.Is(err, ErrChecksum) && resumed {
				_, err = s.fetch(ctx, f, final, st, before)
			}
			if err != nil {
				return err
			}
		}
		before += f.Size
		s.progress(st, before)
	}
	return nil
}

// fetch downloads f into final+".part", verifies and renames it. resumed:
// some of the file was there before.
func (s *Store) fetch(ctx context.Context, f File, final string, st *Status, before int64) (resumed bool, err error) {
	part := final + ".part"
	have := int64(0)
	if fi, err := os.Stat(part); err == nil {
		have = fi.Size()
	}
	if have > f.Size {
		have = 0
	}
	resumed = have > 0
	if have < f.Size {
		stall := s.Stall
		if stall <= 0 {
			stall = 2 * time.Minute
		}
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		stalled := fmt.Errorf("audioml: download stalled for %v", stall)
		watch := time.AfterFunc(stall, func() { cancel(stalled) })
		defer watch.Stop()

		body, from, err := s.open(ctx, f, have)
		if err != nil {
			return resumed, cause(ctx, err)
		}
		defer body.Close()
		flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
		if from == 0 {
			flags |= os.O_TRUNC
			have, resumed = 0, false
		}
		out, err := os.OpenFile(part, flags, 0o644)
		if err != nil {
			return resumed, err
		}
		defer out.Close()
		buf := make([]byte, 256<<10)
		for {
			// a file:// source hears of ctx here alone
			if ctx.Err() != nil {
				return resumed, context.Cause(ctx)
			}
			n, rerr := body.Read(buf)
			if n > 0 {
				watch.Reset(stall)
				if have+int64(n) > f.Size {
					out.Close()
					os.Remove(part)
					return resumed, fmt.Errorf("%w: %s is longer than %d bytes", ErrChecksum, f.Name, f.Size)
				}
				if _, err := out.Write(buf[:n]); err != nil {
					return resumed, err
				}
				have += int64(n)
				s.progress(st, before+have)
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				return resumed, cause(ctx, rerr)
			}
		}
		if have < f.Size {
			return resumed, fmt.Errorf("audioml: %s: %w after %d of %d bytes", f.Name, io.ErrUnexpectedEOF, have, f.Size)
		}
		if err := out.Sync(); err != nil {
			return resumed, err
		}
		if err := out.Close(); err != nil {
			return resumed, err
		}
	}
	sum, _, err := hashFile(part)
	if err != nil {
		return resumed, err
	}
	if sum != f.SHA256 {
		os.Remove(part)
		return resumed, fmt.Errorf("%w: %s", ErrChecksum, f.Name)
	}
	return resumed, os.Rename(part, final)
}

func cause(ctx context.Context, err error) error {
	if c := context.Cause(ctx); c != nil {
		return c
	}
	return err
}

// open reads f from byte from, or from the start when the source cannot
// (the returned offset says which).
func (s *Store) open(ctx context.Context, f File, from int64) (io.ReadCloser, int64, error) {
	addr := f.URL
	if s.BaseURL != "" {
		addr = strings.TrimSuffix(s.BaseURL, "/") + "/" + url.PathEscape(f.Name)
	}
	u, err := url.Parse(addr)
	if err != nil {
		return nil, 0, err
	}
	if u.Scheme == "file" {
		path := filepath.FromSlash(u.Path)
		// a pipe or a device would block where ctx cannot reach
		if st, err := os.Stat(path); err != nil {
			return nil, 0, err
		} else if !st.Mode().IsRegular() {
			return nil, 0, fmt.Errorf("audioml: %s is not a file", f.Name)
		}
		in, err := os.Open(path)
		if err != nil {
			return nil, 0, err
		}
		if _, err := in.Seek(from, io.SeekStart); err != nil {
			in.Close()
			return nil, 0, err
		}
		return in, from, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", version.UserAgent)
	if from > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		return resp.Body, 0, nil
	case resp.StatusCode == http.StatusPartialContent &&
		strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", from)):
		return resp.Body, from, nil
	}
	resp.Body.Close()
	if from > 0 && (resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable) {
		return s.open(ctx, f, 0)
	}
	return nil, 0, fmt.Errorf("audioml: %s: the server answered %s", f.Name, resp.Status)
}

func hashFile(path string) (string, int64, error) {
	in, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	h := sha256.New()
	n, err := io.Copy(h, in)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
