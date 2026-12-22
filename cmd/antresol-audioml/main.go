// Command antresol-audioml runs the server's two audio models in a process
// of its own (internal/audioml starts it):
//
//	antresol-audioml speech   --model M            < f32le mono 48 kHz > speech alone
//	antresol-audioml language --encoder E --decoder D  < excerpts      > JSON lines
//	antresol-audioml check                             loads the runtime
//
// All take --threads N and --lib PATH (the ONNX Runtime library; else
// $VAULT_ONNXRUNTIME, ../lib/antresol beside the executable, the system's).
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"

	"github.com/antresol-app/antresol/internal/audioml"
	"github.com/antresol-app/antresol/internal/audioml/ort"
	"github.com/antresol-app/antresol/internal/audioml/worker"
)

type failure struct {
	code int
	err  error
}

func (f failure) Error() string { return f.err.Error() }

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "antresol-audioml:", err)
		var f failure
		if errors.As(err, &f) {
			os.Exit(f.code)
		}
		if errors.Is(err, worker.ErrInput) {
			os.Exit(audioml.ExitInput)
		}
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return failure{audioml.ExitUsage, errors.New("usage: antresol-audioml speech|language|check [flags]")}
	}
	mode := args[0]
	fs := flag.NewFlagSet(mode, flag.ContinueOnError)
	lib := fs.String("lib", os.Getenv("VAULT_ONNXRUNTIME"), "ONNX Runtime library")
	threads := fs.Int("threads", audioml.DefaultThreads(), "threads of the computation")
	var model, encoder, decoder *string
	switch mode {
	case "speech":
		model = fs.String("model", "", "speech model")
	case "language":
		encoder, decoder = fs.String("encoder", "", "Whisper encoder"), fs.String("decoder", "", "Whisper decoder")
	case "check":
	default:
		return failure{audioml.ExitUsage, fmt.Errorf("unknown mode %q", mode)}
	}
	if err := fs.Parse(args[1:]); err != nil {
		return failure{audioml.ExitUsage, err}
	}
	*threads = max(*threads, 1)
	// the transforms are one goroutine; more procs only spread the collector
	runtime.GOMAXPROCS(min(*threads, runtime.NumCPU()))
	debug.SetGCPercent(50)

	rt, err := ort.Load(libraries(*lib)...)
	if err != nil {
		return failure{audioml.ExitRuntime, err}
	}
	open := func(path string) (*ort.Session, error) {
		s, err := rt.Open(path, *threads)
		if err != nil {
			return nil, failure{audioml.ExitModel, err}
		}
		return s, nil
	}
	switch mode {
	case "speech":
		s, err := open(*model)
		if err != nil {
			return err
		}
		defer s.Close()
		return worker.Speech(stdin, stdout, worker.Bandit(s))
	case "language":
		enc, err := open(*encoder)
		if err != nil {
			return err
		}
		defer enc.Close()
		dec, err := open(*decoder)
		if err != nil {
			return err
		}
		defer dec.Close()
		return worker.Languages(stdin, stdout, worker.Whisper(enc, dec))
	}
	fmt.Fprintln(stdout, "onnxruntime", rt.Version)
	return nil
}

// libraries are where the runtime may be, the given one alone when given.
func libraries(given string) []string {
	if given != "" {
		return []string{given}
	}
	names := []string{"libonnxruntime.so.1", "libonnxruntime.so"}
	if runtime.GOOS == "darwin" {
		names = []string{"libonnxruntime.dylib"}
	}
	var out []string
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, d := range []string{filepath.Join(dir, "..", "lib", "antresol"), dir} {
			for _, n := range names {
				out = append(out, filepath.Join(d, n))
			}
		}
	}
	return append(out, names...)
}
