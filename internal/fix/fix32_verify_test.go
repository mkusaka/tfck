package fix

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

func TestVerifyRejectsUnmappableLocationDespiteMatchingKey(t *testing.T) {
	const decl = "output \"a\" { value = 1 }\n"
	const src = decl + decl
	for _, related := range []bool{false, true} {
		t.Run(fmt.Sprintf("related=%t", related), func(t *testing.T) {
			opt := planFiles(t, map[string]string{"main.tf": src})
			opt.FixSources, opt.Files = true, map[string][]byte{}
			before, err := analysis.Analyze(t.Context(), opt)
			if err != nil || len(before.Diagnostics) != 1 || len(before.Diagnostics[0].Related) != 1 {
				t.Fatal(before.Diagnostics, err)
			}
			// An older diagnostic at the fallback location must not be used as
			// evidence that a diagnostic inside newly inserted text predated it.
			at := analysis.Location{File: "main.tf", Line: 1, Column: 1, EndLine: 1, EndColumn: 1}
			s := Span{len(decl), len(src)}
			if related {
				s = Span{0, len(decl)}
				before.Diagnostics[0].Related[0] = at
			} else {
				before.Diagnostics[0].Range = at
			}
			r := &repair{file: "main.tf", changes: []change{{s, "\n" + decl + "\n"}}}
			got, err := verifyBatch(t.Context(), opt, before, []*repair{r})
			if err != nil || len(got.newErrors) != 1 || got.newErrors[0].Code != "TFCK_DUPLICATE" {
				t.Fatalf("verification: %+v, %v", got.newErrors, err)
			}
		})
	}
}

func TestVerifyCountsAnUnchangedTargetOnce(t *testing.T) {
	const src = `output "x" { value = [for x in [{}, "x", null, {a = 1}] : x.a] }
`
	opt := planFiles(t, map[string]string{"main.tf": src})
	opt.FixSources, opt.Files = true, map[string][]byte{}
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 2 {
		t.Fatal(before.Diagnostics, err)
	}
	a, b := before.Diagnostics[0], before.Diagnostics[1]
	if a.Code != b.Code || a.Address != b.Address || a.Range != b.Range || a.Message == b.Message {
		t.Fatal("need two distinct diagnostics at one site", a, b)
	}
	r := &repair{file: "main.tf", findings: []finding{{diagnostic: a}}, changes: []change{{Span{0, 0}, "\n"}}}
	got, err := verifyBatch(t.Context(), opt, before, []*repair{r})
	if err != nil || got.remaining != 1 || len(got.newErrors) != 0 {
		t.Fatalf("shifted one target: %d remaining, %v new, error %v", got.remaining, got.newErrors, err)
	}
}

func TestVerifyStopsAfterAcceptingDependentEdits(t *testing.T) {
	const src = "locals { old = 1 }\noutput \"value\" { value = local.old }\n"
	opt := planFiles(t, map[string]string{"main.tf": src})
	opt.FixSources, opt.Files = true, map[string][]byte{}
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 0 {
		t.Fatal(before.Diagnostics, err)
	}
	a, b := strings.Index(src, "old"), strings.LastIndex(src, "old")
	batch := []*repair{
		{file: "main.tf", findings: []finding{{}}, changes: []change{{Span{a, a + 3}, "new"}}},
		{file: "main.tf", findings: []finding{{}}, changes: []change{{Span{b, b + 3}, "new"}}},
		{file: "bad.tf", findings: []finding{{}}, changes: []change{{Span{}, `output "bad" { value = var.missing }`}}},
	}
	kept, after, _, err := verify(t.Context(), opt, before, batch, &skipNotes{stderr: io.Discard}, func(v verification) ([]*repair, error) {
		if len(v.changes["bad.tf"]) == 0 {
			return nil, errors.New("tried splitting a verified rename")
		}
		return nil, nil
	})
	if err != nil || len(kept) != 2 || len(after.Diagnostics) != 0 {
		t.Fatal(kept, after.Diagnostics, err)
	}
}

func TestVerifyHonorsTrialBudgetDuringDiscovery(t *testing.T) {
	opt := planFiles(t, map[string]string{"main.tf": "locals {}\n"})
	opt.FixSources, opt.Files = true, map[string][]byte{}
	before, err := analysis.Analyze(t.Context(), opt)
	if err != nil || len(before.Diagnostics) != 0 {
		t.Fatal(before.Diagnostics, err)
	}
	const count = 40
	const empty = "locals {}\n"
	// Every omission removes exactly one independent error. The first
	// phase uses half the budget and splitting the rest uses the other half.
	var batch []*repair
	for i := range count {
		text := fmt.Sprintf("\noutput \"broken%02d\" { value = var.missing%02d }\n", i, i)
		name := fmt.Sprintf("item%02d.tf", i)
		before.Sources[name] = []byte(empty)
		batch = append(batch, &repair{file: name, changes: []change{{Span{len(empty), len(empty)}, text}}, findings: []finding{{}}})
	}
	t.Run("budget", func(t *testing.T) {
		calls := 0
		var notes strings.Builder
		kept, _, _, err := verify(t.Context(), opt, before, batch, &skipNotes{stderr: &notes}, func(verification) ([]*repair, error) {
			calls++
			if calls > 31 {
				return nil, errors.New("ran discovery after the last verification trial")
			}
			return nil, nil
		})
		if err != nil || len(kept) != 0 || !strings.Contains(notes.String(), "verification limit reached") {
			t.Fatal(len(kept), calls, err, notes.String())
		}
	})
	t.Run("reserve trials for subsets", func(t *testing.T) {
		candidates := append([]*repair(nil), batch[:16]...)
		valid := map[*repair]bool{}
		for _, i := range []int{0, 1, 9} {
			r := *candidates[i]
			bad := r.changes[0]
			// Keep the same splice size so the omission and subset searches
			// see this distribution of clean and broken repairs in order.
			text := fmt.Sprintf("\noutput \"valid%02d\" { value = %02d }\n", i, i)
			r.changes = []change{{bad.Span, text + strings.Repeat("\n", len(bad.text)-len(text))}}
			candidates[i], valid[&r] = &r, true
		}
		kept, after, _, err := verify(t.Context(), opt, before, candidates, &skipNotes{stderr: io.Discard}, nil)
		if err != nil || len(kept) == 0 || len(after.Diagnostics) != 0 {
			t.Fatal("lost every clean subset", kept, after.Diagnostics, err)
		}
		for _, r := range kept {
			if !valid[r] {
				t.Fatal("kept a broken repair", r.file)
			}
		}
	})
	t.Run("partial discovery error", func(t *testing.T) {
		want := errors.New("cannot finish discovery")
		kept, _, _, err := verify(t.Context(), opt, before, batch[:1], &skipNotes{stderr: io.Discard}, func(verification) ([]*repair, error) {
			return batch[1:2], want
		})
		if !errors.Is(err, want) || len(kept) != 0 {
			t.Fatal(kept, err)
		}
	})
}
