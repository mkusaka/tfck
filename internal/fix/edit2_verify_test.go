package fix

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

func TestVerifyDuplicateDeclarationProvenance(t *testing.T) {
	const declaration = "output \"a\" { value = 1 }\n"
	const src = declaration + declaration
	opt := planFiles(t, nil)
	opt.Files = map[string][]byte{"main.tf": []byte(src)}
	opt.FixSources = true
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 1 || before.Diagnostics[0].Code != "TFCK_DUPLICATE" || len(before.Diagnostics[0].Related) != 1 {
		t.Fatal(before.Diagnostics, err)
	}
	for _, tc := range []struct {
		name string
		edit change
		new  bool
	}{
		{"both declarations move", change{Span{0, 0}, "\n"}, false},
		{"primary declaration replaced", change{Span{len(declaration), len(src)}, "\n" + declaration}, true},
		{"related declaration replaced", change{Span{0, len(declaration)}, "\n" + declaration}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &repair{file: "main.tf", changes: []change{tc.edit}}
			got, err := verifyBatch(t.Context(), opt, before, []*repair{r})
			if err != nil || len(got.report.Diagnostics) != 1 || (len(got.newErrors) != 0) != tc.new {
				t.Fatalf("after: %v, introduced: %v, error: %v", got.report.Diagnostics, got.newErrors, err)
			}
		})
	}
}

func TestVerifyNewSourceDoesNotChangeBaseline(t *testing.T) {
	opt := planFiles(t, nil)
	opt.Files = map[string][]byte{}
	before := analysis.Report{Sources: map[string][]byte{"already.tf": []byte("# baseline\n")}}
	batch := []*repair{
		{file: "a.tf", source: []byte("locals { a = 1 }\n"), changes: []change{{Span{13, 14}, "2"}}},
		{file: "b.tf", source: []byte("locals { b = 3 }\n"), changes: []change{{Span{13, 14}, "4"}}},
	}
	got, err := verifyBatch(t.Context(), opt, before, batch)
	if err != nil || got.score() != 0 || len(got.report.Diagnostics) != 0 {
		t.Fatal(got.report.Diagnostics, got.newErrors, err)
	}
	if string(got.files["a.tf"]) != "locals { a = 2 }\n" || string(got.files["b.tf"]) != "locals { b = 4 }\n" {
		t.Fatal(got.files)
	}
	if len(before.Sources) != 1 || len(opt.Files) != 0 {
		t.Fatal("trial leaked into its input snapshot", before.Sources, opt.Files)
	}
}

func TestVerifyFollowStopsAndPropagatesErrors(t *testing.T) {
	const src = "output \"a\" { value = 1 }\n"
	const missing = "\noutput \"b\" { value = local.missing }\n"
	opt := planFiles(t, nil)
	opt.Files = map[string][]byte{"main.tf": []byte(src)}
	opt.FixSources = true
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 0 {
		t.Fatal(before.Diagnostics, err)
	}
	r := &repair{file: "main.tf", changes: []change{{Span{len(src), len(src)}, missing}}}
	for _, mode := range []string{"canceled trial", "failed discovery", "no dependent repair", "round limit"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			failed := errors.New("discovery failed")
			var want error
			wantCalls := 1
			switch mode {
			case "canceled trial":
				cancel()
				want, wantCalls = context.Canceled, 0
			case "failed discovery":
				want = failed
			case "round limit":
				wantCalls = maxRounds - 1
			}
			notes := &skipNotes{stderr: io.Discard}
			r.findings = []finding{{}}
			kept, _, _, err := verify(ctx, opt, before, []*repair{r}, notes, func(v verification) ([]*repair, error) {
				calls++
				if calls > maxRounds {
					return nil, errors.New("unbounded verification")
				}
				switch mode {
				case "failed discovery":
					return nil, failed
				case "round limit":
					return []*repair{{file: r.file, changes: []change{{Span{0, 0}, "\n"}}}}, nil
				default:
					return nil, nil
				}
			})
			if !errors.Is(err, want) || calls != wantCalls || want == nil && len(kept) != 0 {
				t.Fatalf("kept %d, followed %d times (want %d), error %v (want %v)", len(kept), calls, wantCalls, err, want)
			}
		})
	}
}

func TestVerifyDropsSmallerOfTwoIndividuallyValidSplices(t *testing.T) {
	const src = `locals { a = 1 }
locals { longer = 2 }
`
	opt := planFiles(t, nil)
	opt.Files = map[string][]byte{"main.tf": []byte(src)}
	opt.FixSources = true
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 0 {
		t.Fatal(before.Diagnostics, err)
	}
	candidate := func(name string) *repair {
		at := strings.Index(src, name+" =")
		return &repair{file: "main.tf", changes: []change{{Span{at, at + len(name)}, "x"}}, findings: []finding{{}}}
	}
	big, small := candidate("longer"), candidate("a")
	batch := []*repair{big, small}
	got, after, files, err := verify(t.Context(), opt, before, batch, &skipNotes{stderr: io.Discard}, nil)
	if err != nil || !slices.Equal(got, []*repair{big}) || len(after.Diagnostics) != 0 || string(files["main.tf"]) != strings.Replace(src, "longer", "x", 1) {
		t.Fatal(got, after.Diagnostics, err)
	}
	if !slices.Equal(batch, []*repair{big, small}) {
		t.Fatal("verification reordered the caller's candidates")
	}
}

func TestVerifyDoesNotFollowAnUnresolvedRepair(t *testing.T) {
	const src = "locals { item = { name = 1 } }\noutput \"a\" { value = local.item.nmae }\n"
	opt := planFiles(t, nil)
	opt.Files = map[string][]byte{"main.tf": []byte(src)}
	opt.FixSources = true
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 1 {
		t.Fatal(before.Diagnostics, err)
	}
	r := &repair{file: "main.tf", changes: []change{{Span{len(src), len(src)}, "output \"b\" { value = var.missing }\n"}}, findings: []finding{{diagnostic: before.Diagnostics[0]}}}
	kept, _, _, err := verify(t.Context(), opt, before, []*repair{r}, &skipNotes{stderr: io.Discard}, func(verification) ([]*repair, error) {
		return nil, errors.New("followed a repair that still leaves its finding")
	})
	if err != nil || len(kept) != 0 {
		t.Fatal(kept, err)
	}
}

func TestRevealedRepairsUseOnlyNewErrorsAndOriginalSpans(t *testing.T) {
	const src = `locals { item = { name = 1 } }
output "a" { value = local.itme.nmae }
output "b" { value = local.itme.nmae }
output "unrelated" { value = local.item.nmae }
`
	opt := planFiles(t, nil)
	opt.Files = map[string][]byte{"main.tf": []byte(src)}
	opt.FixSources = true
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 3 {
		t.Fatal(before.Diagnostics, err)
	}
	batch := []*repair{}
	pos := 0
	for _, d := range before.Diagnostics[:2] {
		at := strings.Index(src[pos:], "itme") + pos
		// Add whitespace before the reference so diagnostic columns shift.
		start := strings.LastIndex(src[:at], "local.")
		batch = append(batch, &repair{file: "main.tf", findings: []finding{{diagnostic: d}}, changes: []change{{Span{start, at + 4}, "    local.item"}}})
		pos = at + 4
	}
	v, err := verifyBatch(t.Context(), opt, before, batch)
	if err != nil || v.remaining != 0 || len(v.newErrors) != 2 {
		t.Fatal(v.remaining, v.newErrors, err)
	}
	for _, mode := range []string{"complete", "partial", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			initial := slices.Clone(batch)
			if mode == "conflict" {
				at := strings.Index(src, "nmae")
				initial = append(initial, &repair{file: "main.tf", changes: []change{{Span{at, at + 4}, "other"}}})
			}
			more, err := revealedRepairs(t.Context(), v, nil, func(d analysis.Diagnostic) bool {
				return mode == "partial" && d.Range.Line == 3
			}, nil, initial)
			if err != nil || (mode == "complete" && len(more) != 2) || (mode != "complete" && len(more) != 0) {
				t.Fatal(more, err)
			}
			for _, r := range more {
				c := r.changes[0]
				at := r.findings[0].diagnostic.Range
				if string(r.source) != src || src[c.Start:c.End] != "nmae" || c.text != "name" || at.Column != 32 {
					t.Fatal(c, at, string(r.source))
				}
			}
		})
	}
}

func TestVerifySalvagesBetweenConflictingCandidates(t *testing.T) {
	// Both renames strand the same reference, so dropping either alone does
	// not help. The third edit can still be accepted independently.
	const src = `locals {
  a = 1
  n = { name = 3 }
}
output "a" { value = local.a }
output "n" { value = local.n.nmae }
`
	opt := planFiles(t, nil)
	opt.Files = map[string][]byte{"main.tf": []byte(src)}
	opt.FixSources = true
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 1 {
		t.Fatal(before.Diagnostics, err)
	}
	candidate := func(search, next string) *repair {
		at := strings.Index(src, search)
		return &repair{file: "main.tf", changes: []change{{Span{at, at + len(search)}, next}}, findings: []finding{{}}}
	}
	a := candidate("a = 1", "c = 1")
	b := candidate("local.a", "local.d")
	good := candidate("nmae", "name")
	good.findings[0].diagnostic = before.Diagnostics[0]
	batch := []*repair{a, b, good}
	kept, after, files, err := verify(t.Context(), opt, before, batch, &skipNotes{stderr: io.Discard}, nil)
	if err != nil || !slices.Equal(kept, []*repair{good}) || len(after.Diagnostics) != 0 || string(files["main.tf"]) != strings.Replace(src, "nmae", "name", 1) {
		t.Fatal(kept, after.Diagnostics, err)
	}
	if !slices.Equal(batch, []*repair{a, b, good}) {
		t.Fatal("verification reordered the caller's candidates")
	}
}
