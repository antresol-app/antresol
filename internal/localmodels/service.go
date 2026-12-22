// Package localmodels is the switch «Local audio models»: off by default;
// switched on it downloads the two models (internal/audioml) into the data
// dir in the background and lends them to the cleaned voice-overs
// (voclean.AudioModels); switched off it takes them back and keeps the files
// until they are deleted.
package localmodels

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/audioml"
)

// Helper is *audioml.Helper.
type Helper interface {
	Check(ctx context.Context) error
	Speech(ctx context.Context, model string, in io.Reader, out io.Writer, o audioml.Options) error
	Languages(ctx context.Context, encoder, decoder string, excerpts [][]float32, o audioml.Options) ([]audioml.Guess, error)
}

// Why the models cannot be used on this server.
const (
	ProblemNoHelper  = "no_helper"  // the image has no helper
	ProblemNoRuntime = "no_runtime" // the helper cannot load ONNX Runtime
)

// Status is the switch and the download (State: audioml.State's values).
type Status struct {
	// Problem: the server cannot run the models (ProblemNoHelper,
	// ProblemNoRuntime); "" when it can.
	Problem string `json:"problem,omitempty"`
	On      bool   `json:"on"`
	State   string `json:"state"`
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
	// Error of a failed download.
	Error string `json:"error,omitempty"`
	// Stored: the bytes the model files take now (finished or not).
	Stored int64 `json:"stored"`
}

// ErrUnavailable: the server cannot run the models.
var ErrUnavailable = errors.New("localmodels: the audio models cannot run on this server")

// ErrOn: the files are not deleted while the models are on.
var ErrOn = errors.New("localmodels: switch the models off first")

// ErrInUse: work switched off a moment ago has not ended yet.
var ErrInUse = errors.New("localmodels: the models are still in use")

// deleteWait: how long Delete waits for that work, polling every deletePoll.
const (
	deleteWait = 5 * time.Second
	deletePoll = 20 * time.Millisecond
)

// Service is one server's. Set its fields, then Start.
type Service struct {
	Store *audioml.Store
	// Helper: nil when the image has none.
	Helper Helper
	// Load and Save keep the switch.
	Load func(ctx context.Context) bool
	Save func(ctx context.Context, on bool) error
	// Changed is told when the models become ready or are switched off (the
	// worker looks at its queue again).
	Changed func()
	Log     func(msg string, args ...any)
	// Models: the speech model and the language one; nil: audioml's (tests).
	Models []audioml.Model

	mu      sync.Mutex
	base    context.Context
	problem string
	on      bool
	// stop ends the download under way
	stop context.CancelFunc
	// use ends when the models are switched off
	use     context.Context
	release context.CancelFunc
	users   int
	// last is closed when the latest download goroutine has ended
	last chan struct{}
}

// Start reads the switch, checks the helper and, when the models are on,
// takes the download up where it was left. ctx is the server's.
func (s *Service) Start(ctx context.Context) {
	problem := ""
	if s.Helper == nil {
		problem = ProblemNoHelper
	} else {
		check, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := s.Helper.Check(check); err != nil {
			problem = ProblemNoRuntime
			s.logf("audio models: the helper does not run", "err", err)
		}
	}
	on := s.Load != nil && s.Load(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.base, s.problem = ctx, problem
	if on && !s.on {
		s.on = true
		s.switchOnLocked()
	}
}

func (s *Service) models() []audioml.Model {
	if s.Models != nil {
		return s.Models
	}
	return []audioml.Model{audioml.SpeechModel, audioml.LanguageModel}
}

func (s *Service) logf(msg string, args ...any) {
	if s.Log != nil {
		s.Log(msg, args...)
	}
}

func (s *Service) switchOnLocked() {
	s.use, s.release = context.WithCancel(s.base)
	if s.problem != "" {
		return
	}
	s.downloadLocked()
}

// downloadLocked fetches what is missing, one model after the other, unless a
// download runs.
func (s *Service) downloadLocked() {
	if s.stop != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.base)
	s.stop = cancel
	// a download switched off a moment ago may still be ending, and the store
	// takes one at a time
	prev, done := s.last, make(chan struct{})
	s.last = done
	go func() {
		defer close(done)
		if prev != nil {
			<-prev
		}
		var err error
		for _, m := range s.models() {
			if _, perr := s.Store.Paths(m); perr == nil {
				continue
			}
			if err = s.Store.Download(ctx, m); err != nil {
				break
			}
		}
		s.mu.Lock()
		if ctx.Err() == nil {
			s.stop = nil
		}
		s.mu.Unlock()
		cancel()
		switch {
		case err == nil:
			s.changed()
		case !errors.Is(err, context.Canceled):
			s.logf("audio models: download", "err", err)
		}
	}()
}

func (s *Service) changed() {
	if s.Changed != nil {
		s.Changed()
	}
}

// SetOn switches the models; on again while they are on retries a failed
// download. ErrUnavailable: the server cannot run them.
func (s *Service) SetOn(ctx context.Context, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base == nil {
		return ErrUnavailable
	}
	if on && s.problem != "" {
		return ErrUnavailable
	}
	if s.Save != nil {
		if err := s.Save(ctx, on); err != nil {
			return err
		}
	}
	switch {
	case on && !s.on:
		s.on = true
		s.switchOnLocked()
		go s.changed() // files kept from before are ready at once
	case on:
		s.downloadLocked()
	case s.on:
		s.on = false
		s.release()
		if s.stop != nil {
			s.stop()
			s.stop = nil
		}
		go s.changed()
	}
	return nil
}

// Delete removes the model files of switched-off models. Work that was using
// them and the download have been told to end; it waits for that, up to
// deleteWait or ctx (ErrInUse), and gives up when they are on again (ErrOn).
func (s *Service) Delete(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, deleteWait)
	defer cancel()
	for {
		if done, err := s.tryDelete(); done {
			return err
		}
		select {
		case <-ctx.Done():
			return ErrInUse
		case <-time.After(deletePoll):
		}
	}
}

// tryDelete removes the files when nothing uses them, under the lock, so
// they cannot be switched on meanwhile; false: still in use.
func (s *Service) tryDelete() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.on {
		return true, ErrOn
	}
	if s.users > 0 {
		return false, nil
	}
	if s.last != nil {
		select {
		case <-s.last:
		default:
			return false, nil
		}
	}
	for _, m := range s.models() {
		if err := s.Store.Remove(m); err != nil {
			return true, err
		}
	}
	return true, nil
}

// Status is what the admin's page shows.
func (s *Service) Status() Status {
	s.mu.Lock()
	st := Status{Problem: s.problem, On: s.on}
	downloading := s.stop != nil
	s.mu.Unlock()
	ready := true
	for _, m := range s.models() {
		ms := s.Store.Status(m)
		st.Total += ms.Total
		st.Done += ms.Done
		ready = ready && ms.State == audioml.Ready
		if ms.State == audioml.Failed && ms.Err != nil {
			st.Error = ms.Err.Error()
		}
		for _, f := range m.Files {
			for _, name := range []string{f.Name, f.Name + ".part"} {
				if fi, err := os.Stat(filepath.Join(s.Store.Dir, name)); err == nil {
					st.Stored += fi.Size()
				}
			}
		}
	}
	switch {
	case ready:
		st.State, st.Error = string(audioml.Ready), ""
	case st.On && downloading:
		st.State, st.Error = string(audioml.Downloading), ""
	case st.Error != "":
		st.State = string(audioml.Failed)
	default:
		st.State = string(audioml.Absent)
	}
	return st
}

// Ready implements voclean.AudioModels.
func (s *Service) Ready() bool {
	s.mu.Lock()
	ok := s.on && s.problem == ""
	s.mu.Unlock()
	if !ok {
		return false
	}
	for _, m := range s.models() {
		if _, err := s.Store.Paths(m); err != nil {
			return false
		}
	}
	return true
}

// Use implements voclean.AudioModels.
func (s *Service) Use(ctx context.Context) (context.Context, func(), bool) {
	if !s.Ready() {
		return ctx, nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return ctx, nil, false
	}
	use, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.use, cancel)
	s.users++
	var once sync.Once
	return use, func() {
		once.Do(func() {
			stop()
			cancel()
			s.mu.Lock()
			s.users--
			s.mu.Unlock()
		})
	}, true
}

// Speech implements voclean.AudioModels.
func (s *Service) Speech(ctx context.Context, in io.Reader, out io.Writer, o audioml.Options) error {
	p, err := s.Store.Paths(s.models()[0])
	if err != nil {
		return err
	}
	return s.Helper.Speech(ctx, p[0], in, out, o)
}

// Languages implements voclean.AudioModels.
func (s *Service) Languages(ctx context.Context, excerpts [][]float32, o audioml.Options) ([]audioml.Guess, error) {
	p, err := s.Store.Paths(s.models()[1])
	if err != nil {
		return nil, err
	}
	return s.Helper.Languages(ctx, p[0], p[1], excerpts, o)
}
