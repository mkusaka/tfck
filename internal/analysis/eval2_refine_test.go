package analysis

import (
	"fmt"
	"slices"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestEval2RangeWitnesses(t *testing.T) {
	const low, high = -1, 1
	rules := []provider.Constraint{{Kind: "integer_range", Min: low, Max: high}}
	for lower := int64(-3); lower <= 3; lower++ {
		for upper := lower; upper <= 3; upper++ {
			src := fmt.Sprintf("var.x >= %d && %d >= var.x", lower, upper)
			e := valuesExpr(t, src)
			d := newDomain("var.x")
			if !d.intersect(e, cty.Number) {
				t.Fatalf("failed to interpret %s", src)
			}
			var outside bool
			for n := int64(-4); n <= 4; n++ {
				if valuesHolds(t, e, cty.NumberIntVal(n)) && (n < low || n > high) {
					outside = true
				}
			}
			w := d.catalogMismatch(rules)
			if (w.value != cty.NilVal) != outside {
				t.Fatalf("%s: outside-range witness = %#v, exists: %t", src, w, outside)
			}
			if outside {
				n, _ := w.value.AsBigFloat().Int64()
				if !valuesHolds(t, e, w.value) || (n >= low && n <= high) || w.at.Filename == "" {
					t.Errorf("%s: false or unlocated witness: %#v", src, w)
				}
			}
			ends := []cty.Value{cty.NumberIntVal(lower)}
			if upper != lower {
				ends = append(ends, cty.NumberIntVal(upper))
			}
			var actual []cty.Value
			for _, sample := range d.witnesses() {
				actual = append(actual, sample.value)
				if sample.at.Filename != "x.tf" {
					t.Errorf("%s: unlabeled endpoint %v", src, sample)
				}
			}
			if !slices.EqualFunc(actual, ends, cty.Value.RawEquals) {
				t.Errorf("%s: endpoints %#v, want %#v", src, actual, ends)
			}
		}
	}
}

func TestEval2EnumWitnesses(t *testing.T) {
	d := newDomain("var.x")
	e := valuesExpr(t, `contains(["alpha", "bravo", "charlie"], var.x) && (var.x == "charlie" || var.x == "alpha")`)
	if !d.intersect(e, cty.String) {
		t.Fatal("failed to interpret an enum intersection")
	}
	cover := []provider.Constraint{{Kind: "enum", Values: []string{"alpha", "charlie"}}}
	if w := d.catalogMismatch(cover); w.value != cty.NilVal {
		t.Errorf("enum is contained in the provider contract: %#v", w)
	}
	gap := []provider.Constraint{{Kind: "enum", Values: []string{"alpha"}}}
	if w := d.catalogMismatch(gap); !w.value.RawEquals(cty.StringVal("charlie")) || w.at.Filename != "x.tf" {
		t.Errorf("missing or wrong enum witness: %#v", w)
	}
	ws := d.witnesses()
	if len(ws) != 2 || !ws[0].value.RawEquals(cty.StringVal("alpha")) || !ws[1].value.RawEquals(cty.StringVal("charlie")) || ws[0].at == ws[1].at {
		t.Errorf("unexpected enum samples: %#v", ws)
	}
}
