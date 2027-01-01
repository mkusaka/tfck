package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// found lists the findings with one of the codes as "CODE line", or all
// findings when no code is given.
func found(t *testing.T, opt Options, codes ...string) string {
	t.Helper()
	var out []string
	for _, d := range check(t, opt).Diagnostics {
		if len(codes) == 0 || slices.Contains(codes, d.Code) {
			out = append(out, fmt.Sprintf("%s %d", d.Code, d.Range.Line))
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// withFiles adds files that the analysis reads from disk or from the snapshot.
func withFiles(t *testing.T, opt Options, files map[string]string) Options {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(opt.Root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, ".tf") {
			opt.Files[name] = []byte(content)
		}
	}
	return opt
}
