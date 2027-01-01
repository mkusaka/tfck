package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/fix"
	"github.com/mkusaka/tfck/internal/lsp"
)

type edit2FailFirst int

func (w *edit2FailFirst) Write(p []byte) (int, error) {
	*w++
	if *w == 1 {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func TestCommandOutputFailures(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": "output \"x\" { value = 1 }\nmodule \"m\" { source = \"./sub\" }\n", "sub/main.tf": "locals {}\n"})
	t.Chdir(root)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"docs"}, "Cannot print documentation"},
		{[]string{"docs", "search", "TFCK_TYPE"}, "Cannot print documentation"},
		{[]string{"--complete", "vari", "--format", "json"}, "Cannot print suggestions"},
		{[]string{"-p", "1", "--rewrite", "2", "--dry-run", "--format", "json"}, "Cannot print changes"},
	} {
		var out edit2FailFirst
		var stderr strings.Builder
		if code := run(tc.args, &out, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) || out != 1 {
			t.Errorf("%v: exit %d, %d writes, stderr %q", tc.args, code, out, &stderr)
		}
	}
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"-p", "1", "--rewrite", "1", "--dry-run"}, 0, ""},
		{[]string{"sub", "--move", "other", "--dry-run"}, 1, "sub -> other"},
		{[]string{"--fix", "--format", "github"}, 0, "0 errors"},
		{[]string{"main.tf:1:1", "--complete", "zzz"}, 2, "nothing can be suggested"},
	} {
		var out, stderr strings.Builder
		if code := run(tc.args, &out, &stderr); code != tc.code || !strings.Contains(out.String()+stderr.String(), tc.want) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", tc.args, code, &out, &stderr)
		}
	}
}

func TestCompletionDirectoryAndLiteralJSON(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": "variable \"root\" { type = string }\n",
		"sub/main.tf": `variable "item" {
  type = string
  description = "An <item> & its name"
}
`,
		"sub/second.tf": "locals {\n  \n}\n",
	})
	t.Chdir(root)
	for _, args := range [][]string{
		{"sub", "--complete", "locals { x = var.it", "--format", "json"},
		{"sub/second.tf:2:3", "--complete", "x = var.it", "--format", "json"},
	} {
		var out, stderr strings.Builder
		if exit := run(args, &out, &stderr); exit != 0 || !strings.Contains(out.String(), `"docs":"An <item> & its name"`) || strings.Contains(out.String(), `"text":"root"`) {
			t.Fatalf("%v: exit %d: %q %q", args, exit, &out, &stderr)
		}
	}
}

func TestReportKeepsRedactedErrorsAndExplicitUnusedPolicy(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf":   "variable \"unused\" { type = string }\noutput \"bad\" { value = local.missing }\n",
		".tfck.hcl": "rules { TFCK_UNUSED = \"off\" }\n",
	})
	t.Chdir(root)
	if exit, out, stderr := runAt(t, "--format json --level info"); exit != 1 || strings.Contains(out, "TFCK_UNUSED") || !strings.Contains(out, "TFCK_REFERENCE") {
		t.Fatal(exit, out, stderr)
	}
	if exit, out, stderr := runAt(t, "--var-file unavailable-private-value.tfvars"); exit != 2 || out != "" || stderr != "Analysis unavailable. Check input files.\n" {
		t.Fatal(exit, out, stderr)
	}
	where, err := newArea(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := lsp.OpenWorkspace(ctx, where.cwd, where.allDirs(), where.modules(), where.covers)
	var stderr strings.Builder
	r := request{level: "info", selected: lsp.Query{All: true}, out: io.Discard, errOut: &stderr}
	if exit := r.report(ctx, w, where); exit != 2 || strings.Contains(stderr.String(), "Analysis unavailable") || stderr.Len() == 0 {
		t.Fatal(exit, &stderr)
	}
}

func TestCheckSelectionAndOrdering(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixFixture(t, root, map[string]string{
		".git/HEAD":      "",
		"a/main.tf":      "module \"m\" { source = \"../z\" }\n",
		"b/main.tf":      "output \"bad\" { value = local.unrelated }\n",
		"z/main.tf":      typo,
		"empty/y.tfvars": "",
	})
	t.Chdir(root)
	if exit, out, stderr := runAt(t, "--format json"); exit != 1 || strings.Index(out, `"file":"b/main.tf"`) < 0 || strings.Index(out, `"file":"b/main.tf"`) > strings.Index(out, `"file":"z/main.tf"`) {
		t.Fatal(exit, out, stderr)
	}
	if exit, out, stderr := runAt(t, "a/main.tf --fix --dry-run"); exit != 0 || strings.Contains(out, "+++ ") {
		t.Fatal(exit, out, stderr)
	}
	if exit, out, stderr := runAt(t, "z --fix"); exit != 0 || strings.Contains(out, "error [TFCK_EXPRESSION]") || !strings.Contains(fixRead(t, root, "z/main.tf"), "local.item.name") {
		t.Fatal(exit, out, stderr)
	}
	fixFixture(t, root, map[string]string{"b/.tfck.hcl": "rules {"})
	if exit, out, stderr := runAt(t, "z/main.tf:2:1 --format json"); exit != 0 || !strings.Contains(out, `"matches"`) || stderr != "" {
		t.Fatal(exit, out, stderr)
	}
	if exit, out, stderr := runAt(t, "--var-file y.tfvars"); exit != 2 || out != "" || !strings.Contains(stderr, "needs the directory of one root module") {
		t.Fatal(exit, out, stderr)
	}
	fixFixture(t, root, map[string]string{"only-empty/main.tf": ""})
	if exit, out, stderr := runAt(t, "only-empty --level info"); exit != 0 || !strings.Contains(out, "0 errors") || stderr != "" {
		t.Fatal(exit, out, stderr)
	}
}

func TestRelocatePreservesSpecialAndSharedLocations(t *testing.T) {
	root := t.TempDir()
	r := []analysis.Location{{File: "main.tf", Line: 2}, {File: "<expression>"}, {}}
	d := analysis.Diagnostic{Range: analysis.Location{File: "main.tf", Line: 1}, Related: r}
	relocate(&area{cwd: root}, filepath.Join(root, "app"), &d)
	if d.Range.File != "app/main.tf" || !slices.Equal(d.Related, []analysis.Location{{File: "app/main.tf", Line: 2}, r[1], r[2]}) || r[0].File != "main.tf" || r[1].File != "<expression>" || r[2].File != "" {
		t.Fatal(d.Range, d.Related, r)
	}
}

func TestRepairHintsAndDocs(t *testing.T) {
	ds := []analysis.Diagnostic{
		{Code: "TFCK_REFERENCE", Severity: "error", Suggestion: "name"},
		{Code: "TFCK_TRY", Severity: "warning"},
	}
	for _, tc := range []struct {
		fixed []fix.Edit
		want  string
	}{
		{nil, ". Try tfck --fix --dry-run for 1 of them\n"},
		{[]fix.Edit{{File: "main.tf"}}, ". Try tfck --fix --unsafe --dry-run for 1 of them, and review the changes\n"},
	} {
		var out strings.Builder
		if err := printReport(&out, "text", jsonReport{Report: analysis.Report{Diagnostics: ds}, Fixed: tc.fixed}); err != nil || !strings.HasSuffix(out.String(), tc.want) {
			t.Fatal(err, &out)
		}
	}
	for _, tc := range []struct{ code, hint string }{
		{"TFCK_REFERENCE", "tfck --fix --dry-run"},
		{"TFCK_TRY", "tfck --fix --unsafe --dry-run"},
		{"TFCK_SCHEMA", ""},
	} {
		out, _ := runDocs(t, 0, tc.code)
		if !strings.Contains(out, tc.hint) || strings.Contains(out, "Ignore one finding: # tfck:ignore "+tc.code+" reason") != (tc.hint != "") || strings.Contains(out, "\ntfck docs codes\n") {
			t.Error(tc.code, out)
		}
	}
}

func TestBadFlagsStayOnProvidedStderr(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	original := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = original }()
	for _, args := range [][]string{{"--unknown"}, {"affected", "--unknown"}, {"init", "--unknown"}} {
		var stderr strings.Builder
		if exit := run(args, io.Discard, &stderr); exit != 2 || stderr.Len() == 0 {
			t.Errorf("%v: %d %q", args, exit, &stderr)
		}
	}
	if info, err := file.Stat(); err != nil || info.Size() != 0 {
		t.Fatal("flag parser bypassed caller's stderr", info, err)
	}
}

type edit2PanicWriter struct{}

func (edit2PanicWriter) Write([]byte) (int, error) { panic("private input") }

func TestCommandPanicIsRedacted(t *testing.T) {
	var stderr strings.Builder
	if exit := run([]string{"version"}, edit2PanicWriter{}, &stderr); exit != 2 || stderr.String() != "Internal failure. Input details redacted.\n" {
		t.Fatal(exit, &stderr)
	}
}

func TestInspectionTypeAndProviderFailure(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": "output \"x\" { value = 1 }\n"})
	var out, stderr strings.Builder
	if exit := run([]string{"type", "--root", root, "1 + 2"}, &out, &stderr); exit != 0 {
		t.Fatal(exit, &stderr)
	}
	var answer struct{ Type string }
	if err := json.Unmarshal([]byte(out.String()), &answer); err != nil || answer.Type != "number" {
		t.Fatal(err, &out)
	}
	rpc := settings{validation: "rpc", binaries: files{filepath.Join(root, "private-provider-path")}}
	if _, _, err := rpc.options(t.Context(), root, &stderr); err == nil || err.Error() != "Provider unavailable" {
		t.Fatal(err, &stderr)
	}
	s := settings{format: "invalid", validation: "rpc", offline: true, mode: "symbolic", profile: "compatible", failOn: "error"}
	if err := s.check("text json"); err == nil || !strings.Contains(err.Error(), "--format") {
		t.Fatal(err)
	}
	for input, want := range map[string]string{
		"fix":                                 "",
		"flag provided but not defined: -fiq": ". Did you mean --fix?",
	} {
		if got := correction(errors.New(input)); got != want {
			t.Error(input, got)
		}
	}
}
