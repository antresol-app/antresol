package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// undocumentedVars are read by the server and left out of the settings
// reference on purpose: addresses of services, changed only to point tests
// at fakes; where the audio helper and its library are, when not in their
// usual place; the version the Jellyfin API reports.
var undocumentedVars = []string{
	"VAULT_ANIME_MAP_URL",
	"VAULT_AUDIOML",
	"VAULT_GOODREADS_URL",
	"VAULT_JELLYFIN_VERSION",
	"VAULT_MYSHOWS_URL",
	"VAULT_ONNXRUNTIME",
	"VAULT_OPENSUBTITLES_BASEURL",
	"VAULT_SHIKIMORI_URL",
	"VAULT_TMDB_BASEURL",
	"VAULT_TMDB_IMAGEBASE",
}

// TestSettingsReferenceIsComplete: every VAULT_* variable the server's code
// reads is in docs/configuration.md and docs/ru/configuration.md, and the
// pages name none the code does not read. A file of another build
// (docs/build-tags.md: *_full.go, go:build sources) is not looked at.
func TestSettingsReferenceIsComplete(t *testing.T) {
	t.Parallel()
	inCode := map[string]bool{}
	name := regexp.MustCompile(`"(VAULT_[A-Z0-9_]+)"`)
	for _, dir := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, "_full.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.HasPrefix(string(src), "//go:build sources") {
				return nil
			}
			for _, m := range name.FindAllStringSubmatch(string(src), -1) {
				inCode[m[1]] = true
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range undocumentedVars {
		if !inCode[v] {
			t.Errorf("%s is in undocumentedVars, but nothing reads it", v)
		}
	}
	for _, page := range []string{"../../docs/configuration.md", "../../docs/ru/configuration.md"} {
		text, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		inPage := map[string]bool{}
		for _, m := range regexp.MustCompile("`(VAULT_[A-Z0-9_]+)`").FindAllStringSubmatch(string(text), -1) {
			inPage[m[1]] = true
		}
		for v := range inCode {
			if !inPage[v] && !slices.Contains(undocumentedVars, v) {
				t.Errorf("%s does not describe %s", page, v)
			}
		}
		for v := range inPage {
			if !inCode[v] {
				t.Errorf("%s describes %s, which nothing reads", page, v)
			}
		}
	}
}
