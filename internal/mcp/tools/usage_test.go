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
// source, so a code added later cannot be forgotten. The codes mcptool answers
// on its own — argument decoding, and the work_dir codes it carries from
// pathguard — never appear in this source and are listed by name.
func TestUsageDocumentsEveryErrorCode(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "toolerr", "toolerr.go"))
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, m := range regexp.MustCompile(`(Code[A-Za-z]+)\s*=\s*"([a-z_]+)"`).FindAllStringSubmatch(string(src), -1) {
		values[m[1]] = m[2]
	}
	used := map[string]bool{
		"internal_error": true, "missing_argument": true, "invalid_arguments": true,
		"work_dir_required": true, "work_dir_invalid": true, "work_dir_not_found": true,
		"work_dir_not_writable": true, "work_dir_denied": true,
	}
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

// Every row of the recovery table is two cells: a bare | inside an action
// splits it, and the reader gets half a sentence.
func TestUsageTableRowsAreTwoCells(t *testing.T) {
	rows := 0
	for _, line := range strings.Split(usageMarkdown, "\n") {
		if !strings.HasPrefix(line, "| ") {
			continue
		}
		rows++
		if n := strings.Count(strings.ReplaceAll(line, `\|`, ""), "|"); n != 3 {
			t.Errorf("a table row has %d cells: %s", n-1, line)
		}
	}
	if rows < 10 {
		t.Fatalf("found %d table rows; the scan is broken", rows)
	}
}
