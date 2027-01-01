package main

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

func runDocs(t *testing.T, exit int, args ...string) (string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	if got := runIn(append([]string{"docs"}, args...), &out, &errOut); got != exit {
		t.Fatalf("docs %v: exit %d, want %d: %s", args, got, exit, errOut.String())
	}
	return out.String(), errOut.String()
}

func TestDocs(t *testing.T) {
	if tree, _ := runDocs(t, 0); !strings.Contains(tree, "\n  rules/cases  Cases — ") {
		t.Fatal(tree)
	}
	if section, _ := runDocs(t, 0, "rules/cases"); !strings.HasPrefix(section, "## Cases\n") {
		t.Fatal(section)
	}
	if _, message := runDocs(t, 2, "rules/case"); !strings.Contains(message, "Nearest ids: rules/cases") {
		t.Fatal(message)
	}
	for _, args := range [][]string{{"search"}, {"search", "two", "words"}, {"rules", "readme"}, {"--unknown"}} {
		runDocs(t, 2, args...)
	}
	runDocs(t, 0, "--help")
	var sections []struct{ ID string }
	list, _ := runDocs(t, 0, "--json")
	// The JSON is indented, and keeps <, > and & readable.
	if !strings.HasPrefix(list, "[\n  {\n") || strings.Contains(list, `\u003c`) {
		t.Fatalf("%.80q", list)
	}
	if all, _ := runDocs(t, 0, "--all"); !strings.Contains(all, "## Cases\n") {
		t.Fatalf("%.80q", all)
	}
	if _, message := runDocs(t, 2, "search"); message != docsUsage+"\n" {
		t.Fatal(message)
	}
	if _, message := runDocs(t, 2, "zzzzqqqq"); strings.Contains(message, "Nearest") {
		t.Fatal(message)
	}
	if json.Unmarshal([]byte(list), &sections) != nil || len(sections) < 30 {
		t.Fatal(list)
	}
}

// Every diagnostic code leads to a section that explains it.
func TestDocsExplainCodes(t *testing.T) {
	source, err := os.ReadFile("../../internal/analysis/ignore.go")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(source), "func knownIgnoreCode(")
	list, _, _ = strings.Cut(list, "return true")
	codes := regexp.MustCompile(`"(TFCK[^"]+)"`).FindAllStringSubmatch(list, -1)
	if len(codes) < 50 {
		t.Fatal("cannot read the codes")
	}
	for _, m := range codes {
		var results []struct{ ID string }
		out, _ := runDocs(t, 0, "search", m[1])
		if err := json.Unmarshal([]byte(out), &results); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range results {
			section, _ := runDocs(t, 0, r.ID)
			found = found || strings.Contains(section, m[1])
		}
		if !found {
			t.Errorf("%s is not documented", m[1])
		}
	}
}
