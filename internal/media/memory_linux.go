//go:build linux

package media

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

// MemoryAvailable is the memory this process's group may still take: the
// kernel's estimate of the machine's (MemAvailable), or what is left under
// the cgroup's limit when that is less (its file pages that can be dropped
// count as free).
func MemoryAvailable() (int64, error) {
	free, err := procValue("/proc/meminfo", "MemAvailable:")
	if err != nil {
		return 0, err
	}
	free <<= 10
	for _, g := range []struct{ limit, used, stat, inactive string }{
		{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory.current", "/sys/fs/cgroup/memory.stat", "inactive_file "},
		{"/sys/fs/cgroup/memory/memory.limit_in_bytes", "/sys/fs/cgroup/memory/memory.usage_in_bytes", "/sys/fs/cgroup/memory/memory.stat", "total_inactive_file "},
	} {
		limit, err := fileNumber(g.limit)
		if err != nil || limit <= 0 || limit >= 1<<60 {
			continue
		}
		used, err := fileNumber(g.used)
		if err != nil {
			continue
		}
		inactive, _ := procValue(g.stat, g.inactive)
		return max(min(free, limit-used+inactive), 0), nil
	}
	return free, nil
}

func fileNumber(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
}

// procValue is the number after key in a "key value [kB]" file.
func procValue(path, key string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), key); ok {
			return strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 10, 64)
		}
	}
	return 0, os.ErrNotExist
}
