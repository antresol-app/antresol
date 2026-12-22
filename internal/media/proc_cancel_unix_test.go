//go:build unix

package media

import (
	"context"
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type wrote struct{ v atomic.Bool }

func (w *wrote) Write(b []byte) (int, error) { w.v.Store(true); return len(b), nil }

// A command held stopped ends when its context is cancelled (the server
// stops while someone watches): the process is resumed before the cancel
// reaches it, or a signal it handles would never be delivered, and it is not
// stopped again after it.
func TestRunYieldingCancelWhileStopped(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	for name, sig := range map[string]syscall.Signal{"default kill": 0, "a signal the process handles": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// no child processes: the shell loops by itself, its TERM trap set
			// before it says so
			cmd := exec.CommandContext(ctx, "sh", "-c", `trap 'exit 3' TERM; echo ready; while :; do :; done`)
			var ready wrote
			cmd.Stdout = &ready
			if sig != 0 {
				cmd.Cancel = func() error { return cmd.Process.Signal(sig) }
			}
			var held atomic.Int32
			done := make(chan error, 1)
			go func() {
				done <- RunYielding(cmd, func() bool {
					if !ready.v.Load() {
						return false
					}
					held.Add(1)
					return true // someone watches, for ever
				}, 10*time.Millisecond)
			}()
			for end := time.Now().Add(10 * time.Second); held.Load() < 3; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("never held")
				}
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("a cancelled run succeeded")
				}
			case <-time.After(5 * time.Second):
				cmd.Process.Kill()
				<-done
				t.Fatal("still running 5 s after the cancel")
			}
		})
	}
}
