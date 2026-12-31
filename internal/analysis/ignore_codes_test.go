package analysis

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A new finding must be added to the public list of codes that a comment can name.
func TestIgnoreKnowsEveryCode(t *testing.T) {
	code := regexp.MustCompile(`"(TFCK_[A-Z_]+|TFCK-V\d+)", (?:Severity: )?"?`)
	for _, pattern := range []string{"*.go", "../provider/*.go"} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatal(pattern, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range code.FindAllStringSubmatch(string(src), -1) {
				if !knownIgnoreCode(m[1]) && !strings.HasPrefix(m[1], "TFCK_TEST_") {
					t.Errorf("%s: %s is missing from knownIgnoreCode", file, m[1])
				}
			}
		}
	}
}
