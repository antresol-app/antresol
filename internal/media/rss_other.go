//go:build !linux

package media

import "errors"

var errNoProc = errors.New("media: no /proc on this platform")

// ProcessRSS: unsupported off Linux (no /proc).
func ProcessRSS(int) (int64, error) { return 0, errNoProc }

// MemoryLimit: unsupported off Linux.
func MemoryLimit() (int64, error) { return 0, errNoProc }

// MemoryAvailable: unsupported off Linux.
func MemoryAvailable() (int64, error) { return 0, errNoProc }
