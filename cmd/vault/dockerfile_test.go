package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The server runs as a child of an init, not as the container's process 1:
// process 1 inherits every orphan of the container and the server waits only
// for its own children, so an ffmpeg orphaned by a crashed addon or a cut
// short `docker exec` stayed a zombie for good.
func TestImageRunsUnderTini(t *testing.T) {
	b, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !regexp.MustCompile(`(?m)^ENTRYPOINT \["/usr/bin/tini", "--", "/usr/local/bin/antresol-entrypoint"\]$`).MatchString(text) {
		t.Error(`Dockerfile: ENTRYPOINT must start with ["/usr/bin/tini", "--", ...]`)
	}
	if n := strings.Count(text, "\nENTRYPOINT "); n != 1 {
		t.Errorf("Dockerfile: %d ENTRYPOINT lines, want 1", n)
	}
	// installed in the runtime stage's apt-get, with the other packages
	runtime := text[strings.Index(text, "AS library"):]
	if !regexp.MustCompile(`apt-get install[^\n]*\\\n(?:[^\n]*\\\n)*[^\n]*\btini\b`).MatchString(runtime) {
		t.Error("Dockerfile: the library stage does not install tini")
	}
	// the entrypoint script hands over with exec, so a signal tini passes on reaches the server
	if !strings.Contains(text, "exec setpriv") || !strings.Contains(text, "exec /usr/local/bin/vault") {
		t.Error("Dockerfile: the entrypoint script must end in exec (setpriv or the server)")
	}
}
