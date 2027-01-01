package fix

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

func TestConflictFilterMatchesAllPairs(t *testing.T) {
	rng := rand.New(rand.NewPCG(23, 39))
	conflict := func(a, b Span) bool {
		return a.Start == b.Start || a.Start < b.Start && b.Start < a.End || b.Start < a.Start && a.Start < b.End
	}
	for range 150 {
		var batch []*repair
		for i := 0; i < 12; i++ {
			edits := randomEdits(rng, 20)
			if len(edits) != 0 {
				batch = append(batch, &repair{file: []string{"a.tf", "b.tf", "c.tf"}[rng.IntN(3)], changes: edits})
			}
		}
		got := withoutConflicts(slices.Clone(batch), nil)
		for _, a := range batch {
			keep := true
			for _, b := range batch {
				if a == b || a.file != b.file {
					continue
				}
				for _, x := range a.changes {
					for _, y := range b.changes {
						keep = keep && !conflict(x.Span, y.Span)
					}
				}
			}
			if slices.Contains(got, a) != keep {
				t.Fatalf("%s: splices %v, keep=%v", a.file, a.changes, keep)
			}
		}
	}
}

func TestCollectAssumedNamesButNeverInstalledSources(t *testing.T) {
	const src = `resource "fixture_item" "a" { nmae = "x" }`
	at := strings.Index(src, "nmae") + 1
	const installed = ".terraform/modules/a/main.tf"
	report := analysis.Report{
		Sources:   map[string][]byte{"main.tf": []byte(src), installed: []byte(src)},
		LocalDirs: map[string]bool{".": true, ".terraform/modules/a": true},
	}
	for _, file := range []string{"main.tf", installed} {
		report.Diagnostics = append(report.Diagnostics, analysis.Diagnostic{
			Code: "TFCK-V001", Severity: "warning", Suggestion: "name",
			Range: analysis.Location{File: file, Line: 1, Column: at, EndLine: 1, EndColumn: at + 4},
		})
	}
	for _, unsafe := range []bool{false, true} {
		got, err := collect(t.Context(), report, unsafe, nil, func(analysis.Diagnostic) bool { return false }, nil)
		if err != nil || (unsafe && len(got) != 1) || (!unsafe && len(got) != 0) {
			t.Fatal(unsafe, got, err)
		}
		if unsafe && (got[0].file != "main.tf" || got[0].safety != "unsafe" || string(apply(got[0].source, got[0].changes)) != strings.Replace(src, "nmae", "name", 1)) {
			t.Fatal(got[0])
		}
	}
}
