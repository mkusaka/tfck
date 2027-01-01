package fix

import (
	"io"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

func TestCollectDropsSuggestionsWithoutAToken(t *testing.T) {
	const src = `x = lookup(local.values, "${var.key}", 1)`
	const expr = `"${var.key}"`
	at := strings.Index(src, expr) + 1
	report := analysis.Report{
		Sources:   map[string][]byte{"main.tf": []byte(src)},
		LocalDirs: map[string]bool{".": true},
		Diagnostics: []analysis.Diagnostic{{
			Code: "TFCK_HIDDEN_ATTRIBUTE", Severity: "warning",
			Details: provider.Details{Suggestion: "name"},
			Range:   analysis.Location{File: "main.tf", Line: 1, Column: at, EndLine: 1, EndColumn: at + len(expr)},
		}},
	}
	got, err := collect(t.Context(), report, false, nil, func(analysis.Diagnostic) bool { return false }, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("computed key produced a repair: %v, %v", got, err)
	}
}

func TestPlanRepairsNewlyLoadedLocalModule(t *testing.T) {
	const main = `module "child" { soruce = "./child" }
`
	const child = `output "value" { value = try(1, 2) }
`
	opt := planFiles(t, map[string]string{"main.tf": main, "child/main.tf": child})
	got, err := Plan(t.Context(), opt, true, Limit{}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"main.tf":       strings.Replace(main, "soruce", "source", 1),
		"child/main.tf": strings.Replace(child, "try(1, 2)", "1", 1),
	} {
		if out := patched(t, string(got.original[file]), got.changes[file]); out != want {
			t.Errorf("plan for %s = %q, want %q; edits: %v", file, out, want, got.Edits)
		}
	}
}

func TestPlanDoesNotRebaseAcrossRemovedText(t *testing.T) {
	const src = `variable "items" {
  type = list(string)
  default = []
  nullable = false
}
locals { empty = var.items == try([], ["fallback"]) }
`
	// The unrepresentable comparison rewrite would make this branch live.
	// Do not keep its dependent rename without the rewrite that revealed it.
	const branch = `locals { item = { name = 1 } }
output "value" { value = local.empty ? local.item.nmae : 0 }
`
	opt := planFiles(t, map[string]string{"main.tf": src, "branch.tf": branch})
	opt.Concrete, opt.IgnoreEnvironment = true, true
	var notes strings.Builder
	got, err := Plan(t.Context(), opt, true, Limit{}, &notes)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(src, `try([], ["fallback"])`, `[]`, 1)
	if text := patched(t, src, got.changes["main.tf"]); text != want || len(got.changes["branch.tf"]) != 0 || !strings.Contains(notes.String(), "TFCK_COMPARE] skipped fix: overlaps an earlier edit") {
		t.Fatalf("planned %q; edits: %v; notes: %s", text, got.Edits, &notes)
	}
}
