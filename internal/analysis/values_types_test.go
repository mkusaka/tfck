package analysis

import (
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
)

func valuesTyped(exact cty.Type) *module {
	return &module{session: &session{}, items: map[string]*decl{
		"var.v": {done: true, exact: exact, val: cty.UnknownVal(exact), nonNull: true},
	}}
}

// The shape that declarations and syntax establish, or dynamic.
func TestValuesExactType(t *testing.T) {
	object := cty.Object(map[string]cty.Type{"s": cty.String, "l": cty.List(cty.Number), "m": cty.Map(cty.Bool)})
	m := valuesTyped(object)
	dynamic := cty.DynamicPseudoType
	strs := cty.Tuple([]cty.Type{cty.String, cty.String})
	for src, want := range map[string]cty.Type{
		"var.v.s": cty.String, "var.v.l[0]": cty.Number, "var.v.l[var.v.s]": cty.Number, "var.v.m[var.v.s]": cty.Bool, "var.v[var.v.s]": dynamic,
		`var.v["s"]`: cty.String, "var.v.nope": dynamic, "var.absent.a": dynamic, "[var.v][0].s": cty.String,
		`{ a = var.v.s, (var.v.s) = 1 }`: dynamic, "{ a = var.v.s }": cty.Object(map[string]cty.Type{"a": cty.String}),
		`["a", "b"]`: strs, "[for x in var.v.l : x]": cty.List(cty.Number), "[for i, x in var.v.l : i]": cty.List(cty.Number),
		"{ for k, x in var.v.m : k => x }": cty.Map(cty.Bool), "{ for k, x in var.v.m : k => k... }": cty.Map(cty.List(cty.String)),
		`[for k, x in var.v : k]`: cty.List(cty.String), "[for k, x in toset(var.v.l) : k]": cty.List(dynamic),
		"[for x in var.v.l : [for y in var.v.m : [x, y]]]": cty.List(cty.List(cty.Tuple([]cty.Type{cty.Number, cty.Bool}))),
		"var.v.s == null ? var.v.l : var.v.l":              cty.List(cty.Number), "true ? 1 : var.v.s": cty.String, "true ? var.v.l : var.v.m": dynamic,
		"true ? [var.nope] : [var.nope]": dynamic, "null": dynamic, "1": cty.Number, `"a${var.v.s}"`: cty.String, `"${var.v.l}"`: cty.List(cty.Number),
		"1 + 2": cty.Number, "!true": cty.Bool, "values(var.v.m)": cty.List(cty.Bool), "core::tostring(1)": cty.String,
		"tonumber(var.v.s)": cty.Number, "tobool(var.v.s)": cty.Bool, "tostring(null)": dynamic, "upper(var.v.s)": dynamic,
	} {
		if got := m.exactType(valuesExpr(t, src), nil, 0); !got.Equals(want) {
			t.Errorf("%s = %#v, want %#v", src, got, want)
		}
	}
}

// Traversals keep type and nullness only as far as declarations prove them.
func TestValuesTraversalFacts(t *testing.T) {
	inner := cty.Object(map[string]cty.Type{"s": cty.String})
	typ := cty.Object(map[string]cty.Type{"t": cty.Tuple([]cty.Type{cty.String, cty.Number}), "o": inner})
	value := cty.UnknownVal(typ).RefineNotNull()
	m := &module{session: &session{}, items: map[string]*decl{"var.v": {done: true, val: value}}}
	ctx := &hcl.EvalContext{}
	for src, want := range map[string]cty.Type{
		"var.v.t": typ.AttributeType("t"), `var.v["o"]`: inner, "var.v.nope": cty.DynamicPseudoType,
		"var.v.o.s": cty.DynamicPseudoType, // The object may be null.
		"var.v.t.s": cty.DynamicPseudoType, "var.v[0]": cty.DynamicPseudoType,
	} {
		if got := m.fact(valuesExpr(t, src), ctx); !got.Type.Equals(want) || got.NonNull {
			t.Errorf("%s = %+v, want %#v", src, got, want)
		}
	}
	m.items["var.v"].val = cty.TupleVal([]cty.Value{cty.StringVal("a"), cty.NumberIntVal(1)})
	for src, want := range map[string]cty.Type{"var.v[1]": cty.Number, "var.v[2]": cty.DynamicPseudoType} {
		if got := m.fact(valuesExpr(t, src), ctx); !got.Type.Equals(want) {
			t.Errorf("%s = %+v, want %#v", src, got, want)
		}
	}
}
