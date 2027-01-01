package rule

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestDocument compares docs/codes.md with the list. Set TFCK_UPDATE=1 to
// write it.
func TestDocument(t *testing.T) {
	var b strings.Builder
	b.WriteString("# Diagnostic codes\n\nEvery finding has one of these codes. `tfck docs CODE` prints the entry and what the documentation says about it. Level is the usual severity; a finding that is only possible can have a lower one. A rule that is `off` needs an entry in [`.tfck.hcl`](rules.md#rule-levels). Repair says what `tfck --fix` does for some of the findings; unsafe ones also need `--unsafe`.\n\n| Code | Level | Repair | Meaning |\n| --- | --- | --- | --- |\n")
	for _, r := range All {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", r.Code, r.Level, r.Fix, r.Summary)
	}
	path := filepath.Join("..", "..", "docs", "codes.md")
	if os.Getenv("TFCK_UPDATE") != "" {
		if err := os.WriteFile(path, []byte(b.String()), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != b.String() {
		t.Error("docs/codes.md is out of date: run TFCK_UPDATE=1 go test ./internal/rule")
	}
}

func TestEveryCodeIsListed(t *testing.T) {
	if !slices.IsSortedFunc(All, func(a, b Rule) int { return strings.Compare(a.Code, b.Code) }) {
		t.Error("the list is not sorted")
	}
	used := map[string]bool{}
	code := regexp.MustCompile(`"(TFCK_[A-Z_]+|TFCK-V[0-9]+)"`)
	settings := []string{"TFCK_CACHE_DIR", "TFCK_CONFIG"} // The latter marks .tfck.hcl itself in editors.
	for _, dir := range []string{"analysis", "provider", "fix", "lsp"} {
		paths, _ := filepath.Glob(filepath.Join("..", dir, "*.go"))
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range code.FindAllStringSubmatch(string(src), -1) {
				used[m[1]] = true
				if _, ok := Lookup(m[1]); !ok && !slices.Contains(settings, m[1]) {
					t.Errorf("%s uses the unlisted code %s", path, m[1])
				}
			}
		}
	}
	for _, r := range All {
		if !used[r.Code] {
			t.Errorf("no check reports %s", r.Code)
		}
		if r.Summary == "" || !slices.Contains([]string{"error", "warning", "info", "deferred", "off"}, r.Level) || !slices.Contains([]string{"", "safe", "unsafe"}, r.Fix) {
			t.Errorf("incomplete entry %+v", r)
		}
	}
}
