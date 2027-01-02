package fix

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

func TestPlanRefusesUncheckedCallers(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte("locals { item = { name = 1 } }\noutput \"n\" { value = local.item.nmae }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		unread []string
		edits  int
		note   string
	}{{nil, 1, ""}, {[]string{filepath.Join(root, "live")}, 0, "it cannot be checked in live, which calls this module"}} {
		var notes bytes.Buffer
		got, err := Plan(t.Context(), analysis.Options{Root: root, IgnoreEnvironment: true}, false, Limit{Unread: tc.unread}, &notes)
		if err != nil || len(got.Edits) != tc.edits || !strings.Contains(notes.String(), tc.note) {
			t.Errorf("unread %v: %d edits, %q, %v", tc.unread, len(got.Edits), notes.String(), err)
		}
	}
}

// What a repair reveals in the module itself is no reason to refuse it.
func TestConditionalErrorsOfCallers(t *testing.T) {
	report := func(severity, message, file string) analysis.Report {
		return analysis.Report{Diagnostics: []analysis.Diagnostic{{Code: "TFCK_EXPRESSION", Severity: severity, Message: message, Range: analysis.Location{File: file}}}}
	}
	when := func(inputs ...string) analysis.Report {
		r := report("warning", "Invalid index, when var."+strings.Join(inputs, " is true, or when var.")+" is true", "main.tf")
		for _, name := range inputs {
			r.Diagnostics[0].AllCases = append(r.Diagnostics[0].AllCases, analysis.Case{Inputs: map[string]json.RawMessage{name: json.RawMessage("true")}})
		}
		return r
	}
	for _, tc := range []struct {
		before, after analysis.Report
		want          bool
	}{
		{analysis.Report{}, report("error", "Invalid index", "main.tf"), true},
		{analysis.Report{}, report("error", "Invalid index", "../app/main.tf"), true},
		{analysis.Report{}, report("warning", "Invalid index, when var.a is true", "main.tf"), true},
		{analysis.Report{}, report("warning", "Invalid index, when var.a is true", "../app/main.tf"), false},
		{analysis.Report{}, report("warning", "Unused", "main.tf"), false},
		{report("warning", "Invalid index, when var.a is true", "main.tf"), report("warning", "Invalid index, when var.a is true, or when var.b is true", "main.tf"), false},
		{when("a"), when("a", "b"), true},
		{when("a", "b"), when("b"), false},
	} {
		if got := addsError(tc.before, tc.after, "../app"); got != tc.want {
			t.Errorf("%+v: %v", tc.after.Diagnostics[0], got)
		}
	}
}

// A message names three cases, but a repair may not move the fourth either.
func TestHiddenCasesOfCallers(t *testing.T) {
	failsIn := func(env string) analysis.Report {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(`variable "env" {
  type     = string
  nullable = false
  validation {
    condition     = contains(["dev", "prod", "qa", "staging", "test"], var.env)
    error_message = "Unknown."
  }
}
output "v" { value = contains(["dev", "prod", "qa", "`+env+`"], var.env) ? [][0] : 0 }
`), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := analysis.Analyze(t.Context(), analysis.Options{Root: root, Cases: true})
		if err != nil || !slices.ContainsFunc(r.Diagnostics, func(d analysis.Diagnostic) bool { return d.MoreCases == 1 }) {
			t.Fatal(r.Diagnostics, err)
		}
		return r
	}
	before := failsIn("staging")
	if addsError(before, failsIn("staging"), "../app") {
		t.Error("the same cases count as new")
	}
	if !addsError(before, failsIn("test"), "../app") {
		t.Error("a new case is hidden behind the three that are shown")
	}
}

// Nor may it fix one resource and break another in the same way.
func TestMovedErrorsOfCallers(t *testing.T) {
	at := func(address string) analysis.Report {
		return analysis.Report{Diagnostics: []analysis.Diagnostic{{Code: "TFCK_EXPRESSION", Severity: "error", Address: address, Message: "Invalid index", Range: analysis.Location{File: "main.tf"}}}}
	}
	if addsError(at("output.a"), at("output.a"), "../app") || !addsError(at("output.a"), at("output.b"), "../app") {
		t.Error("errors are not told apart by address")
	}
}

func TestSettleLimit(t *testing.T) {
	reasons := map[string]int{}
	refuse := check{func(r []repair) bool { return len(r) == 0 }, false, "refused"}
	settle(make([]repair, 40), []check{refuse}, func(_ *repair, reason string) { reasons[reason]++ })
	if reasons["refused"] != 32 || reasons["verification limit reached"] != 8 {
		t.Error(reasons)
	}
}

// Dropping a repair for one caller can break another that was content before.
func TestSettleAsksAgain(t *testing.T) {
	names := func(repairs []repair) string {
		out := ""
		for _, r := range repairs {
			out += r.file
		}
		return out
	}
	var all []repair
	for _, name := range []string{"a", "b", "c"} {
		all = append(all, repair{file: name})
	}
	needs := func(r, other string) func(string) bool {
		return func(s string) bool { return !strings.Contains(s, r) || strings.Contains(s, other) }
	}
	without := func(r string) func(string) bool { return func(s string) bool { return !strings.Contains(s, r) } }
	for _, tc := range []struct {
		name   string
		checks []func(string) bool
		want   string
	}{
		{"all agree", []func(string) bool{without("x"), without("y")}, "abc"},
		{"the first needs what the second refuses", []func(string) bool{needs("a", "b"), without("b")}, "c"},
		{"the second needs what the first refuses", []func(string) bool{without("b"), needs("a", "b")}, "c"},
		{"a chain", []func(string) bool{needs("a", "b"), needs("b", "c"), without("c")}, ""},
		{"one refuses everything", []func(string) bool{needs("a", "b"), func(s string) bool { return s == "" }}, ""},
	} {
		var checks []check
		for _, accepts := range tc.checks {
			fine := func(repairs []repair) bool { return accepts(names(repairs)) }
			checks = append(checks, check{fine, fine(all), "refused"})
		}
		dropped := 0
		got := settle(all, checks, func(*repair, string) { dropped++ })
		if names(got) != tc.want || dropped != len(all)-len(got) {
			t.Errorf("%s: kept %q and dropped %d, want %q", tc.name, names(got), dropped, tc.want)
		}
		for i, accepts := range tc.checks {
			if !accepts(names(got)) {
				t.Errorf("%s: check %d does not accept %q", tc.name, i, names(got))
			}
		}
	}
}
