package analysis

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func TestFactClaims(t *testing.T) {
	walk := func(name string, key cty.Value) hcl.Expression {
		return &hclsyntax.ScopeTraversalExpr{Traversal: hcl.Traversal{hcl.TraverseRoot{Name: "var"}, hcl.TraverseAttr{Name: name}, hcl.TraverseIndex{Key: key}}}
	}
	m := &module{session: &session{}, items: map[string]*decl{
		"var.nil":        {done: true, val: cty.NilVal},
		"var.bad":        {done: true, invalid: true, val: cty.StringVal("bad"), exact: cty.String},
		"var.good":       {done: true, origin: "default", val: cty.StringVal("good"), exact: cty.String},
		"var.unknown":    {done: true, val: cty.UnknownVal(cty.String)},
		"var.flag":       {done: true, val: cty.UnknownVal(cty.Bool).RefineNotNull()},
		"var.null_flag":  {done: true, val: cty.NullVal(cty.Bool)},
		"var.tup":        {done: true, val: cty.TupleVal([]cty.Value{cty.NumberIntVal(1)})},
		"var.obj":        {done: true, val: cty.ObjectVal(map[string]cty.Value{"yes": cty.StringVal("v"), "no": cty.NullVal(cty.String), "absent_default": cty.NullVal(cty.String)}), defaults: &typeexpr.Defaults{DefaultValues: map[string]cty.Value{"yes": cty.StringVal("v"), "no": cty.NullVal(cty.String)}}},
		"var.list":       {done: true, val: cty.ListVal([]cty.Value{cty.NumberIntVal(1)})},
		"local.inferred": {done: true, val: cty.DynamicVal, expr: block2Expr(t, `length("123")`)},
		"local.known":    {done: true, val: cty.NullVal(cty.String), expr: block2Expr(t, `"known in another context"`)},
		"module.child":   {done: true, val: cty.EmptyObjectVal},
	}, calls: map[string]*moduleCall{"child": {shape: cty.Zero, instances: []*module{{}}}}}
	unknown := facts{Type: cty.DynamicPseudoType}
	number := facts{Type: cty.Number, Safe: true, NonNull: true}
	for _, tc := range []struct {
		src  string
		want facts
	}{
		{`var.nil`, unknown}, {`var.bad`, unknown}, {`module.child`, unknown}, {`each.key`, unknown}, {`count.index`, unknown},
		{`var.good`, facts{Type: cty.String, Safe: true, NonNull: true, NonEmpty: true}},
		{`tonumber(42)`, number}, {`core::tostring(42)`, facts{Type: cty.String, Safe: true, NonNull: true}},
		{`tobool(false)`, facts{Type: cty.Bool, Safe: true, NonNull: true}},
		{`length(var.list)`, number}, {`length("x")`, number}, {`length([1])`, number}, {`length({x=1})`, number},
		{`true ? null : null`, facts{Type: cty.DynamicPseudoType, Null: true}},
		{`var.flag ? "yes" : ""`, facts{Type: cty.String, Safe: true, NonNull: true}},
		{`var.flag ? "" : "yes"`, facts{Type: cty.String, Safe: true, NonNull: true}},
		{`var.flag ? var.unknown : ""`, facts{Type: cty.String, Safe: true}},
		{`(null ? true : false) ? 1 : 2`, facts{Type: cty.Number, NonNull: true}},
		{`var.null_flag ? 1 : 2`, facts{Type: cty.Number, NonNull: true}},
		{`var.flag ? (null ? 1 : 2) : 3`, facts{Type: cty.Number, NonNull: true}},
		{`var.flag ? 3 : (null ? 1 : 2)`, facts{Type: cty.Number, NonNull: true}},
		{`var.flag ? (each.key == "x") : false`, unknown},
		{`var.flag ? null : length(false)`, unknown}, {`var.flag ? length(false) : null`, unknown},
		{`local.inferred`, facts{Type: cty.DynamicPseudoType, Safe: true, NonNull: true}},
		{`local.known`, facts{Type: cty.String, Safe: true, Null: true}},
		{`var.obj.yes`, facts{Type: cty.String, Safe: true, NonNull: true}},
		{`var.obj.no`, facts{Type: cty.String, Safe: true}},
		{`var.obj.absent_default`, facts{Type: cty.String, Safe: true}},
	} {
		got := m.fact(block2Expr(t, tc.src), &hcl.EvalContext{Variables: bindings{"count": cty.NumberIntVal(5)}})
		if got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.src, got, tc.want)
		}
	}
	for _, key := range []cty.Value{cty.NullVal(cty.String), cty.UnknownVal(cty.String), cty.StringVal("yes").Mark("sensitive")} {
		if got := m.fact(walk("obj", key), nil); got != unknown {
			t.Errorf("cannot infer from key %v: %+v", key, got)
		}
	}
	if got := m.fact(walk("tup", cty.NumberIntVal(-1)), nil); got != unknown {
		t.Errorf("negative tuple index: %+v", got)
	}
	if got := m.fact(nil, nil); got != unknown {
		t.Errorf("nil expression: %+v", got)
	}
	for _, depth := range []int{24, 25} {
		e := block2Expr(t, strings.Repeat("(", depth)+"1"+strings.Repeat(")", depth))
		if got := m.fact(e, nil); got.Safe != (depth == 24) {
			t.Errorf("depth %d: %+v", depth, got)
		}
	}
	m.Concrete = true
	m.parent = &module{}
	if got := m.factsAt(block2Expr(t, "var.good"), nil, 0, true); !got.NonEmpty {
		t.Errorf("child default is part of its contract: %+v", got)
	}
}

func TestExactShape(t *testing.T) {
	m := &module{items: map[string]*decl{
		"var.bad":      {done: true, invalid: true, exact: cty.String},
		"var.inexact":  {done: true},
		"thing.item":   {done: true, exact: cty.String},
		"var.child":    {done: true, exact: cty.Object(map[string]cty.Type{"value": cty.Bool})},
		"module.child": {done: true},
	}, calls: map[string]*moduleCall{"child": {shape: cty.Zero, instances: []*module{{items: map[string]*decl{
		"output.value": {done: true, val: cty.Zero, exact: cty.Number},
	}}}}}}
	for _, tc := range []struct {
		src  string
		want cty.Type
	}{
		{`thing.item`, cty.DynamicPseudoType}, {`var.bad`, cty.DynamicPseudoType}, {`var.inexact`, cty.DynamicPseudoType},
		{`flag ? [1] : [2,3]`, cty.DynamicPseudoType}, {`flag ? [1] : "x"`, cty.DynamicPseudoType}, {`flag ? "x" : [1]`, cty.DynamicPseudoType},
		{`{(key)=1}`, cty.DynamicPseudoType}, {`{"${key}-suffix"=1}`, cty.DynamicPseudoType}, {`{(123)=1}`, cty.DynamicPseudoType},
		{`var.child.value`, cty.Bool}, {`module.child.value`, cty.Number},
		{`[for k in xs : k]`, cty.List(cty.String)}, {`[for k,v in xs : [k,v]]`, cty.List(cty.Tuple([]cty.Type{cty.String, cty.String}))},
		{`[for k,v in ns : [k,v]]`, cty.List(cty.Tuple([]cty.Type{cty.Number, cty.Number}))},
	} {
		got := m.exactType(block2Expr(t, tc.src), map[string]cty.Type{"flag": cty.Bool, "xs": cty.Set(cty.String), "ns": cty.Set(cty.Number)}, 0)
		if !got.Equals(tc.want) {
			t.Errorf("%s: got %s, want %s", tc.src, got.FriendlyName(), tc.want.FriendlyName())
		}
	}
	for _, n := range []int{24, 25} {
		e := block2Expr(t, strings.Repeat("[", n)+"1"+strings.Repeat("]", n))
		got := m.exactType(e, nil, 0)
		for range n {
			got = got.TupleElementType(0)
		}
		if got.HasDynamicTypes() != (n == 25) {
			t.Errorf("depth %d: %s", n, got.FriendlyName())
		}
	}
}

func FuzzFactShape(f *testing.F) {
	for _, seed := range []string{`{plain=[1,true],"quoted key"=null}`, `[for k,v in [1] : v]`, `true ? 1 : "x"`, `{(missing)=1}`, `{123=1}`, `(1 + 2)`, `"${true}"`, `[null, ""]`} {
		f.Add(seed, uint8(2))
	}
	f.Fuzz(func(t *testing.T, src string, n uint8) {
		if len(src) > 1024 {
			t.Skip()
		}
		m := &module{}
		key := fmt.Sprintf("key %x", []byte(src))
		source := fmt.Sprintf(`{%q = [%d, true], literal = ""}`, key, n)
		e := block2Expr(t, source)
		v, ds := e.Value(nil)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		got := m.fact(e, nil)
		if !got.Safe || !got.NonNull || !got.Type.Equals(v.Type()) || !m.exactType(e, nil, 0).Equals(v.Type()) {
			t.Fatalf("%s: facts %+v, value %s", source, got, v.Type().FriendlyName())
		}
		if e, ds := hclsyntax.ParseExpression([]byte(src), "main.tf", hcl.InitialPos); !ds.HasErrors() {
			_ = m.exactType(e, nil, 0)
			_ = m.fact(e, nil)
		}
	})
}
