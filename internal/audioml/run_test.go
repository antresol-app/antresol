//go:build unix

package audioml

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
)

// The test binary is its own fake helper: AUDIOML_FAKE says how it behaves.
func TestMain(m *testing.M) {
	switch os.Getenv("AUDIOML_FAKE") {
	case "":
		os.Exit(m.Run())
	case "copy":
		io.Copy(os.Stdout, os.Stdin)
	case "short":
		io.CopyN(os.Stdout, os.Stdin, 4)
		io.Copy(io.Discard, os.Stdin)
	case "args":
		io.WriteString(os.Stdout, strings.Join(os.Args[1:], " "))
	case "tick":
		for {
			os.Stdout.Write([]byte{0})
			time.Sleep(5 * time.Millisecond)
		}
	case "noruntime":
		os.Stderr.WriteString("cannot load")
		os.Exit(ExitRuntime)
	case "badmodel":
		os.Exit(ExitModel)
	case "badinput":
		os.Exit(ExitInput)
	case "crash":
		os.Stderr.WriteString("boom")
		os.Exit(1)
	case "oom":
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		time.Sleep(time.Minute)
	case "json":
		io.Copy(io.Discard, os.Stdin)
		io.WriteString(os.Stdout, `{"lang":"eng","prob":0.9}`+"\n"+`{"silent":true}`+"\n")
	}
	os.Exit(0)
}

func fake(t *testing.T, how string) *Helper {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("signals")
	}
	t.Setenv("AUDIOML_FAKE", how)
	h, err := Find(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestHelperMissing(t *testing.T) {
	t.Setenv("VAULT_AUDIOML", "")
	t.Setenv("PATH", t.TempDir())
	if _, err := Find(""); !errors.Is(err, ErrNoHelper) {
		t.Fatalf("got %v", err)
	}
	if _, err := Find(t.TempDir() + "/no-such"); !errors.Is(err, ErrNoHelper) {
		t.Fatalf("got %v", err)
	}
	t.Setenv("VAULT_AUDIOML", os.Args[0])
	if h, err := Find(""); err != nil || h.Path != os.Args[0] {
		t.Fatal(h, err)
	}
}

func TestSpeechStreamsAndOptions(t *testing.T) {
	ctx := context.Background()
	in := bytes.Repeat([]byte{1, 2, 3, 4}, 1<<18)
	var out bytes.Buffer
	if err := fake(t, "copy").Speech(ctx, "m", bytes.NewReader(in), &out, Options{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(in, out.Bytes()) {
		t.Fatalf("%d bytes out of %d", out.Len(), len(in))
	}
	if err := fake(t, "short").Speech(ctx, "m", bytes.NewReader(in), io.Discard, Options{}); err == nil {
		t.Fatal("a short answer passed")
	}
	h := fake(t, "args")
	h.Library = "/l.so"
	out.Reset()
	h.run(ctx, Options{Threads: 3}, nil, &out, "speech", "--model", "m")
	if got := out.String(); got != "speech --threads 3 --lib /l.so --model m" {
		t.Fatalf("args %q", got)
	}
	out.Reset()
	h.run(ctx, Options{Threads: 3, OneThread: true}, nil, &out, "check")
	if got := out.String(); got != "check --threads 1 --lib /l.so" {
		t.Fatalf("args %q", got)
	}
}

type full struct{}

func (full) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestSpeechReportsItsOwnEnds(t *testing.T) {
	in := bytes.Repeat([]byte{1, 2, 3, 4}, 1<<18)
	h := fake(t, "copy")
	err := h.Speech(context.Background(), "m", bytes.NewReader(in), full{}, Options{})
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("a full disk: %v", err)
	}
	broken := io.MultiReader(bytes.NewReader(in), iotest.ErrReader(io.ErrClosedPipe))
	if err := h.Speech(context.Background(), "m", broken, io.Discard, Options{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("a broken source: %v", err)
	}
}

func TestTypedErrors(t *testing.T) {
	for how, want := range map[string]error{"noruntime": ErrNoRuntime, "badmodel": ErrBadModel, "badinput": ErrBadInput, "oom": ErrKilled} {
		if err := fake(t, how).Check(context.Background()); !errors.Is(err, want) {
			t.Errorf("%s: %v", how, err)
		}
	}
	var he *HelperError
	if err := fake(t, "crash").Check(context.Background()); !errors.As(err, &he) || he.Stderr != "boom" {
		t.Errorf("crash: %v", err)
	}
}

func TestLanguagesAnswers(t *testing.T) {
	h := fake(t, "json")
	got, err := h.Languages(context.Background(), "e", "d", [][]float32{{1}, {0}}, Options{})
	if err != nil || len(got) != 2 || got[0].Lang != "eng" || !got[1].Silent {
		t.Fatal(got, err)
	}
	if _, err := h.Languages(context.Background(), "e", "d", [][]float32{{1}}, Options{}); err == nil {
		t.Fatal("two answers for one excerpt passed")
	}
	if got, err := h.Languages(context.Background(), "e", "d", nil, Options{}); err != nil || got != nil {
		t.Fatal(got, err)
	}
}

type counter struct{ n atomic.Int64 }

func (c *counter) Write(p []byte) (int, error) { c.n.Add(int64(len(p))); return len(p), nil }

func wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func TestHoldResumeAndCancel(t *testing.T) {
	old := yieldEvery
	yieldEvery = 10 * time.Millisecond
	t.Cleanup(func() { yieldEvery = old })
	h := fake(t, "tick")
	var busy atomic.Bool
	var out counter
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.run(ctx, Options{Busy: busy.Load}, nil, &out, "speech") }()
	wait(t, "output", func() bool { return out.n.Load() > 3 })

	held := func() bool {
		before := out.n.Load()
		time.Sleep(200 * time.Millisecond)
		return out.n.Load() == before
	}
	busy.Store(true)
	wait(t, "the hold", held)
	busy.Store(false)
	at := out.n.Load()
	wait(t, "the resume", func() bool { return out.n.Load() > at+3 })

	busy.Store(true)
	wait(t, "the second hold", held)
	cancel() // a held helper still dies
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancel did not end a held helper")
	}
}

func TestLimit(t *testing.T) {
	old := yieldEvery
	yieldEvery = 10 * time.Millisecond
	t.Cleanup(func() { yieldEvery = old })
	err := fake(t, "tick").run(context.Background(), Options{Limit: 100 * time.Millisecond}, nil, io.Discard, "speech")
	if !errors.Is(err, ErrTimeLimit) {
		t.Fatal(err)
	}
}
