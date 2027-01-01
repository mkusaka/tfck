package main

import (
	"bytes"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
	"strings"
	"testing"
)

// A place is printed once, and the reason of skipped checks once.
func TestTextReportRepeats(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `module "a" { source = "./m" }
module "b" { source = "./m" }
variable "x" {
  type = string
  validation {
    condition     = length(var.x) > 3
    error_message = "m"
  }
}
variable "y" {
  type = string
  validation {
    condition     = length(var.y) > 3
    error_message = "m"
  }
}
`,
		"m/main.tf": `locals { x = try("a", "b") }
`,
	})
	for level, want := range map[string]int{"warn": 1, "info": 2} {
		var out, stderr bytes.Buffer
		runIn([]string{root, "--level", level}, &out, &stderr)
		if strings.Count(out.String(), "[TFCK_TRY]") != 1 || strings.Count(out.String(), "deferred [TFCK_CONDITION]") != want ||
			strings.Contains(out.String(), "(and 1 more") != (level == "warn") || !strings.Contains(out.String(), "2 deferred") {
			t.Errorf("%s: %s%s", level, out.String(), stderr.String())
		}
	}
}

func TestPrintedChanges(t *testing.T) {
	edit := func(old, new string) lsp.Edit {
		return lsp.Edit{Place: lsp.Place{File: "a.tf", Line: 2, Column: 3}, Old: old, New: new}
	}
	at := edit("", "").Place.String()
	var out bytes.Buffer
	changes := lsp.Changes{From: "m", To: "n", Edits: []lsp.Edit{edit("", "\nx = 1\r\n"), edit("x\ny\n", ""), edit("a", "b"), edit("a\nb", "c\nd")}}
	if err := printChanges(&out, changes); err != nil {
		t.Fatal(err)
	}
	want := at + " add\nx = 1\n" + at + " delete\nx\ny\n" + at + " a -> b\n" + at + "\n- a\n- b\n+ c\n+ d\nm -> n\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestPrintedReport(t *testing.T) {
	d := func(file, severity string, line int) analysis.Diagnostic {
		return analysis.Diagnostic{Code: "C", Severity: severity, Message: "m", Range: analysis.Location{File: file, Line: line, Column: 1, EndLine: line, EndColumn: 2}}
	}
	report := jsonReport{Report: analysis.Report{
		Diagnostics: []analysis.Diagnostic{d("a b.tf", "info", 1), d("a b.tf", "info", 1), d("a b.tf", "deferred", 2), d("a b.tf", "deferred", 3), d("c.tf", "deferred", 1)},
		InSource:    []analysis.Diagnostic{d("a b.tf", "warning", 4)},
		Deferred:    2,
	}}
	report.Diagnostics[4].Message = "alone"
	print := func(format string, full bool) string {
		report.full = full
		var out bytes.Buffer
		if err := printReport(&out, format, report); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	const total = "0 errors, 2 deferred, 0 suppressed\n"
	// Equal findings print once, and deferred checks of one kind share a line.
	if got, want := print("text", false), "a b.tf:1:1 info [C] m\na b.tf:2:1 deferred [C] m (and 1 more, see --level info)\nc.tf:1:1 deferred [C] alone\n"+total; got != want {
		t.Errorf("%q", got)
	}
	if got, want := print("text", true), "a b.tf:1:1 info [C] m\na b.tf:2:1 deferred [C] m\na b.tf:3:1 deferred [C] m\nc.tf:1:1 deferred [C] alone\n"+total; got != want {
		t.Errorf("%q", got)
	}
	if got := print("github", false); got != "::notice file=a b.tf,line=1,endLine=1,col=1,endColumn=2,title=C::m\n"+total {
		t.Errorf("%q", got)
	}
	got := print("sarif", false)
	for text, n := range map[string]int{`"level":"note"`: 5, `"level":"warning"`: 1, `"suppressions"`: 1, `"uri":"a%20b.tf"`: 5} {
		if strings.Count(got, text) != n {
			t.Error("sarif", text, got)
		}
	}
}

func TestPrintedHits(t *testing.T) {
	place := lsp.Place{File: "a.tf", Line: 1, Column: 2}
	at := place.String()
	var b strings.Builder
	printHits(&b, []lsp.Hit{
		{File: "a.tf", Text: "x {\r\n  y\n}", In: "locals"},
		{File: "a.tf", Declares: true, Symbols: []*lsp.Symbol{{Address: "local.x", Place: place, Docs: "d1\nd2", Type: "string", Default: "def", Value: "val", URL: "https://example.invalid", References: []lsp.Place{place, place}}}},
		{File: "a.tf", Text: "y", Symbols: []*lsp.Symbol{{Address: "local.y", Place: place, Type: "bool"}}},
	})
	want := "a.tf:1:1 info x { ...\n  in: locals\n" +
		at + " info local.x\n  docs: d1\n    d2\n  type: string\n  default: def\n  value: val\n  url: https://example.invalid\n  references: " + at + "\n    " + at + "\n" +
		"a.tf:1:1 info y\n  local.y " + at + "\n    type: bool\n"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}
