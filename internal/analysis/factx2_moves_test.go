package analysis

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestMoveOrderingAcrossModuleBoundaries(t *testing.T) {
	type move struct {
		from, to string
		scope    int
	}
	declare := func(x move) moveStatement {
		addr := func(src string) stateAddress {
			tr, ds := hcl.AbsTraversalForExpr(block2Expr(t, src))
			if ds.HasErrors() {
				t.Fatal(ds)
			}
			got, bad := parseStateAddress(tr)
			if got == nil || bad != nil {
				t.Fatalf("bad test address %s", src)
			}
			return got
		}
		from, to := addr(x.from), addr(x.to)
		return moveStatement{from: from, to: to, whole: from.last().key == cty.NilVal && to.last().key == cty.NilVal, scope: x.scope}
	}
	for _, tc := range []struct {
		name string
		a, b move
		want bool
	}{
		{"group move consumes a moved child source", move{"module.old", "module.new", 0}, move{"module.old.terraform_data.a", "terraform_data.b", 0}, true},
		{"group move consumes a moved child destination", move{"module.old", "module.new", 0}, move{"terraform_data.a", "module.old.terraform_data.b", 0}, true},
		{"child moves into group destination", move{"terraform_data.a", "module.new.terraform_data.b", 0}, move{"module.old", "module.new", 0}, true},
		{"resource group consumes moved instance source", move{"terraform_data.r", "terraform_data.other", 0}, move{"terraform_data.r[0]", "terraform_data.extra[0]", 0}, true},
		{"reindexed child runs after module move", move{"module.m[0]", "module.m[1]", 0}, move{"module.m[0].terraform_data.a", "module.m[0].terraform_data.b", 1}, false},
		{"same scope is not inheritance", move{"module.m[0]", "module.m[1]", 0}, move{"module.m[0].terraform_data.a", "module.m[0].terraform_data.b", 0}, true},
		{"rename isn't a reindex", move{"module.m[0]", "module.n[0]", 0}, move{"module.m[0].terraform_data.a", "module.m[0].terraform_data.b", 1}, true},
		{"move into nested module isn't a reindex", move{"module.m[0]", "module.n.module.a", 0}, move{"module.m[0].terraform_data.a", "module.m[0].terraform_data.b", 1}, true},
		{"whole module includes all its instances", move{"module.m[1]", "module.n", 0}, move{"module.old", "module.m", 0}, true},
		{"whole resource contains an unindexed instance", move{"terraform_data.a", "terraform_data.b", 0}, move{"terraform_data.c[0]", "terraform_data.a", 0}, true},
		{"unrelated depth is not an exact match", move{"module.m", "module.n", 0}, move{"module.a", "module.m.module.a", 0}, true},
		{"longer source cannot match shorter endpoint", move{"module.m.module.a", "module.n", 0}, move{"module.b[0]", "module.m[1]", 0}, false},
		{"a moved parent precedes a move of its child", move{"module.m.module.a", "module.n", 0}, move{"module.old", "module.m", 0}, true},
	} {
		if got := moveDependsOn(declare(tc.a), declare(tc.b)); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
	prefix := stateAddress{{"module.m", cty.DynamicVal}}
	concrete := stateAddress{{"module.m", cty.NumberIntVal(7)}}
	if !prefixMoveMatches(prefix, concrete, false, false) || !prefixMoveMatches(concrete, prefix, false, false) {
		t.Error("an unknown declaration module index excluded a concrete instance")
	}
}

func TestMoveConflictCertaintyAndCancellation(t *testing.T) {
	opt := snapshot(t, `variable "n" { type = number }
module "child" {
 source = "./child"
 count = var.n
}
moved {
 from = terraform_data.root_a
 to = terraform_data.root_b
}
moved {
 from = terraform_data.root_b
 to = terraform_data.root_a
}
`)
	opt.Files["child/main.tf"] = []byte(`moved {
 from = terraform_data.a
 to = terraform_data.b
}
moved {
 from = terraform_data.a
 to = terraform_data.c
}`)
	r := check(t, opt)
	n := 0
	for _, d := range r.Diagnostics {
		if d.Code != "TFCK_MOVED" {
			continue
		}
		n++
		if d.Range.File == "main.tf" && (d.Certainty != "definite" || !strings.Contains(d.Message, "Cyclic")) || d.Range.File == "child/main.tf" && (d.Certainty != "possible" || !strings.Contains(d.Message, "conflicting destinations")) {
			t.Errorf("wrong move certainty: %+v", d)
		}
	}
	if n != 2 {
		t.Fatalf("missing conflict or cycle: %+v", r.Diagnostics)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := &session{ctx: ctx, seen: map[string]bool{}}
	a := stateAddress{{"terraform_data.a", cty.NilVal}}
	b := stateAddress{{"terraform_data.b", cty.NilVal}}
	(&module{session: s}).checkMoveCycles([]moveStatement{{from: a, to: b, whole: true}, {from: b, to: a, whole: true}})
	if len(s.report.Diagnostics) != 0 {
		t.Errorf("move check continued after cancellation: %+v", s.report.Diagnostics)
	}
}

func TestMoveTypoWarningIdentifiesType(t *testing.T) {
	reg, err := provider.Load("testdata/language_schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	opt := snapshot(t, `moved {
 from = ex_thin.old
 to = ex_thing.new
}
`)
	opt.Provider = reg
	m := factx2Module(t, opt)
	m.run()
	m.checkMoves()
	n := 0
	for _, d := range m.report.Diagnostics {
		if d.Code == "TFCK_MOVED" {
			n++
			if d.Severity != "warning" || d.Actual != "ex_thin" || d.Suggestion != "ex_thing" || d.Range.Line != 2 {
				t.Errorf("bad source typo finding: %+v", d)
			}
		}
	}
	if n != 1 {
		t.Errorf("want source typo warning; got %+v", m.report.Diagnostics)
	}
}

func TestLookupAddressUnknownShapes(t *testing.T) {
	m := factx2Module(t, snapshot(t, `module "child" { source = "./child" }
resource "terraform_data" "counted" { count = 1 }
resource "terraform_data" "keyed" { for_each = {} }
resource "terraform_data" "single" {}
`))
	unknownList := cty.UnknownVal(cty.List(cty.EmptyObject)).Refine().CollectionLengthLowerBound(2).NewValue()
	for _, tc := range []struct {
		address                string
		key, shape             cty.Value
		wantFound, wantUnknown bool
	}{
		{"terraform_data.counted", cty.NilVal, unknownList, false, false},
		{"terraform_data.counted", cty.DynamicVal, unknownList, false, true},
		{"terraform_data.keyed", cty.StringVal("a"), cty.UnknownVal(cty.Map(cty.EmptyObject)), false, true},
		{"terraform_data.single", cty.NilVal, cty.NilVal, true, false},
		{"module.child", cty.NilVal, cty.NilVal, false, true},
	} {
		m.items[tc.address].val = tc.shape
		p, d, maybe := m.lookupAddress(stateAddress{{tc.address, tc.key}}, false, false)
		if (p == m) != tc.wantFound || (d != nil) != tc.wantFound || maybe != tc.wantUnknown {
			t.Errorf("%s (%v): owner=%p found=%p unknown=%t", tc.address, tc.key, p, d, maybe)
		}
	}
	m.items["module.child"].block = &hcl.Block{Type: "module", Body: factx2Body(t, `count = 2`)}
	m.calls = map[string]*moduleCall{"child": {shape: unknownList}}
	nested := stateAddress{{"module.child", cty.Zero}, {"terraform_data.inner", cty.NilVal}}
	if p, d, maybe := m.lookupAddress(nested, false, false); p != nil || d != nil || !maybe {
		t.Errorf("a known module index does not prove a nested resource exists: %p, %p, %t", p, d, maybe)
	}
	m.items["module.child"].block = m.items["terraform_data.single"].block
	if p, d, maybe := m.lookupAddress(stateAddress{{"module.child", cty.NilVal}}, true, true); p != nil || d != nil || maybe {
		t.Errorf("treated a non-module declaration as a module: %p, %p, %t", p, d, maybe)
	}
}

func TestAddressParseComputedKeys(t *testing.T) {
	for _, tc := range []struct {
		key      string
		scope    bindings
		want     string
		errorKey bool
	}{
		{"each.key", eachBindings(cty.StringVal("name"), cty.True), `terraform_data.x["name"].`, false},
		{"each.missing", eachBindings(cty.StringVal("name"), cty.True), "", true},
		{"each.key", eachBindings(cty.StringVal("private").Mark("sensitive"), cty.True), "", true},
	} {
		source := fmt.Sprintf("terraform_data.x[%s]", tc.key)
		tr := (&module{}).addressTraversal(block2Expr(t, source), tc.scope)
		a, r := parseStateAddress(tr)
		if a.identity() != tc.want || (r != nil) != tc.errorKey || r != nil && string(r.SliceBytes([]byte(source))) != tc.key {
			t.Errorf("%s: got %q at %v, want %q", source, a.identity(), r, tc.want)
		}
	}
}
