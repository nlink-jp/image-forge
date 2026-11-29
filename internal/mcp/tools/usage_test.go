package tools

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The manual is the only thing a client reads before its first call, so every
// code this server returns has a row in its recovery table — read off the
// source, so a code added later cannot be forgotten. The work_dir codes come
// from pathguard through mcptool/workdir and are listed by name.
func TestUsageDocumentsEveryErrorCode(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "toolerr", "toolerr.go"))
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, m := range regexp.MustCompile(`(Code[A-Za-z]+)\s*=\s*"([a-z_]+)"`).FindAllStringSubmatch(string(src), -1) {
		values[m[1]] = m[2]
	}
	used := map[string]bool{"internal_error": true, "work_dir_not_found": true, "work_dir_not_writable": true}
	for _, dir := range []string{".", filepath.Join("..", "workspace"), filepath.Join("..", "..", "cli")} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range regexp.MustCompile(`toolerr\.(Code[A-Za-z]+)`).FindAllStringSubmatch(string(b), -1) {
				if v, ok := values[m[1]]; ok {
					used[v] = true
				}
			}
		}
	}
	if len(used) < 10 {
		t.Fatalf("found %d codes; the scan is broken", len(used))
	}
	for code := range used {
		if !strings.Contains(usageMarkdown, "| "+code+" |") {
			t.Errorf("usage.md's recovery table has no row for %q", code)
		}
	}
}
