// Package fsutil holds file-system helpers that more than one package needs
// and that must not differ between them: the path-containment test of the
// sandbox, the folder rules, the addons' holds and the library API (Within),
// and the write that a reader never sees half of (WriteFileAtomic).
package fsutil

import (
	"path/filepath"
	"strings"
)

// Within reports whether p is base or lies below it. Both are expected clean
// and of the same kind (absolute, or both relative); a sibling that only
// shares a name prefix ("/media2" against "/media") is not within, and the
// root contains every absolute path.
func Within(base, p string) bool {
	if p == base {
		return true
	}
	sep := string(filepath.Separator)
	if base == sep {
		return strings.HasPrefix(p, sep)
	}
	return len(p) > len(base) && strings.HasPrefix(p, base) && p[len(base)] == filepath.Separator
}
