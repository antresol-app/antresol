// Package testexec writes the programs tests run, such as a fake ffmpeg.
package testexec

import (
	"os"
	"syscall"
)

// Write is os.WriteFile for a file that will be executed. A process forked
// by another goroutine while the file is open for writing holds that
// descriptor until its exec, and running the file meanwhile fails with
// "text file busy" on Linux (golang.org/issue/22315), which parallel tests
// hit. ForkLock keeps forks out until the file is closed.
func Write(path string, data []byte) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, data, 0o755)
}
