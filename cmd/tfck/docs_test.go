package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/rule"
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

// The entry alone explains an error, but not when a check warns or gives up.
func TestDocsExplainCodes(t *testing.T) {
	for _, r := range rule.All {
		text, _ := runDocs(t, 0, strings.ToLower(r.Code))
		if !strings.HasPrefix(text, r.Code+" ("+r.Level+")\n"+r.Summary+"\n") || r.Level != "error" && !strings.Contains(text, "\ntfck docs ") {
			t.Errorf("%s is not documented:\n%s", r.Code, text)
		}
	}
}

// The commands in the skill must exist, and its codes as well.
func TestSkill(t *testing.T) {
	var out, errOut bytes.Buffer
	if exit := runIn([]string{"skill"}, &out, &errOut); exit != 0 || !strings.HasPrefix(out.String(), "---\nname: tfck\n") {
		t.Fatal(exit, out.String(), errOut.String())
	}
	text := out.String()
	for _, m := range regexp.MustCompile(`(?m)(?:^|\s)(--[a-z][a-z-]*)`).FindAllStringSubmatch(text, -1) {
		if !strings.Contains(usage, m[1]) {
			t.Errorf("unknown option %s", m[1])
		}
	}
	for _, code := range regexp.MustCompile(`TFCK[_-][A-Z0-9_]+`).FindAllString(text, -1) {
		if _, ok := rule.Lookup(code); !ok {
			t.Errorf("unknown code %s", code)
		}
	}
}

func TestCorrections(t *testing.T) {
	for _, tc := range []struct{ arg, want string }{
		{"--formt", "Did you mean --format?"}, {"--nonsense", "not defined: -nonsense\n"}, {"affcted", "Did you mean tfck affected?"},
		{"check", "tfck checks without a command"}, {"rename", "Did you mean --rename?"}, {"modules/none", "no such file or directory: modules/none\n"},
	} {
		var out, errOut bytes.Buffer
		if exit := runIn([]string{tc.arg}, &out, &errOut); exit != 2 || !strings.Contains(errOut.String(), tc.want) {
			t.Errorf("%s: exit %d, %q", tc.arg, exit, errOut.String())
		}
	}
}
