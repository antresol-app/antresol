package media

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"
)

// RunPipeYielding runs from and to (neither started, neither with a Stdout
// or Stdin of its own) with from's stdout piped into to's stdin, as
// RunYieldingLimit runs one command: both held stopped while busy says, both
// killed once they have run (not been held stopped) longer than limit (0:
// no limit), and each resumed before its Cancel runs (a command made with
// exec.CommandContext is cancelled with its context). When one of them
// fails, the other is killed at once: a reader whose writer died sees an end
// of input, and what it wrote must not be taken for whole. The error is the
// first one, named by the side that had it.
func RunPipeYielding(from, to *exec.Cmd, busy func() bool, every, limit time.Duration) error {
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	from.Stdout, to.Stdin = pw, pr
	cmds := []*exec.Cmd{from, to}
	names := []string{"writer", "reader"}

	var mu sync.Mutex // guards cancelled, and the stop and go against Cancel
	cancelled := false
	for _, c := range cmds {
		if cancel := c.Cancel; cancel != nil {
			c.Cancel = func() error {
				mu.Lock()
				defer mu.Unlock()
				cancelled = true
				ResumeProcess(c.Process)
				return cancel()
			}
		}
	}
	kill := func(c *exec.Cmd) {
		if c.Process != nil {
			ResumeProcess(c.Process) // a stopped process does not die of SIGKILL on every platform at once
			c.Process.Kill()
		}
	}
	if err := from.Start(); err != nil {
		pr.Close()
		pw.Close()
		return fmt.Errorf("%s: %w", names[0], err)
	}
	pw.Close() // the writer's own copy is the only one: the reader sees its end
	if err := to.Start(); err != nil {
		pr.Close()
		kill(from)
		from.Wait()
		return fmt.Errorf("%s: %w", names[1], err)
	}
	pr.Close() // the reader's own copy is the only one: a writer whose reader died gets EPIPE

	type result struct {
		i   int
		err error
	}
	done := make(chan result, len(cmds))
	for i, c := range cmds {
		go func() { done <- result{i, c.Wait()} }()
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	exited := make([]bool, len(cmds))
	var first error
	paused, killed := false, false
	var ran time.Duration
	last := time.Now()
	for left := len(cmds); left > 0; {
		select {
		case r := <-done:
			left--
			exited[r.i] = true
			if r.err != nil && first == nil {
				first = fmt.Errorf("%s: %w", names[r.i], r.err)
				if killed {
					first = fmt.Errorf("ran past its time limit (%v): %w", limit, first)
				}
				for i, c := range cmds {
					if !exited[i] {
						kill(c)
					}
				}
			}
		case <-tick.C:
			now := time.Now()
			if !paused {
				ran += now.Sub(last)
			}
			last = now
			if limit > 0 && ran > limit && !killed {
				killed = true
				for i, c := range cmds {
					if !exited[i] {
						kill(c)
					}
				}
				continue
			}
			if b := busy(); b != paused {
				mu.Lock()
				if !cancelled {
					for i, c := range cmds {
						if exited[i] {
							continue
						}
						if b {
							PauseProcess(c.Process)
						} else {
							ResumeProcess(c.Process)
						}
					}
					paused = b
				}
				mu.Unlock()
			}
		}
	}
	if first == nil && killed {
		first = fmt.Errorf("ran past its time limit (%v)", limit)
	}
	return first
}
