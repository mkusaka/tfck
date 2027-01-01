package fix

import (
	"bytes"
	"os"
	"path/filepath"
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
	} {
		if got := addsError(tc.before, tc.after, "../app"); got != tc.want {
			t.Errorf("%+v: %v", tc.after.Diagnostics[0], got)
		}
	}
}
