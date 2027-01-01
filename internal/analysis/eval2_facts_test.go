package analysis

import (
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/zclconf/go-cty/cty"
)

func TestEval2FactsOfModuleOutputs(t *testing.T) {
	str := cty.String
	known := cty.StringVal("result")
	child := &module{items: map[string]*decl{
		"output.valid":     {done: true, val: known, exact: str},
		"output.pending":   {val: known, exact: str},
		"output.invalid":   {done: true, invalid: true, val: known, exact: str},
		"output.protected": {done: true, val: known.Mark("sensitive"), exact: str},
		"output.untyped":   {done: true, val: known},
	}}
	call := &moduleCall{shape: cty.Zero, instances: []*module{child}}
	m := &module{session: &session{}, items: map[string]*decl{
		"module.child": {done: true}, "module.rejected": {done: true, invalid: true},
	}, calls: map[string]*moduleCall{"child": call, "rejected": call}}
	for _, tc := range []struct {
		src                 string
		safe, declaredShape bool
	}{
		{`module.child.valid`, true, true},
		{`module.child["valid"]`, true, true},
		{`module.child.pending`, false, false},
		{`module.child.invalid`, false, false},
		{`module.child.protected`, true, false},
		{`module.child.untyped`, true, false},
		{`module.child.missing`, false, false},
		{`module.rejected.valid`, false, false},
	} {
		e := valuesExpr(t, tc.src)
		if f := m.fact(e, nil); f.Safe != tc.safe || f.NonNull != tc.safe {
			t.Errorf("%s: facts %+v, safe and non-null should be %t", tc.src, f, tc.safe)
		}
		want := cty.DynamicPseudoType
		if tc.declaredShape {
			want = str
		}
		if got := m.exactType(e, nil, 0); !got.Equals(want) {
			t.Errorf("%s: type %#v, want %#v", tc.src, got, want)
		}
	}
}

func TestEval2FactsUnderBindings(t *testing.T) {
	shape, defaults, ds := typeexpr.TypeConstraintWithDefaults(valuesExpr(t, `object({ nest = optional(object({ text = optional(string, "d") }), {}) })`))
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	str, number, dynamic := cty.String, cty.Number, cty.DynamicPseudoType
	symbol := cty.UnknownVal(str)
	m := &module{session: &session{Options: Options{Concrete: true}}, items: map[string]*decl{
		"var.obj":    {done: true, val: cty.UnknownVal(shape.WithoutOptionalAttributesDeep()), nonNull: true, defaults: defaults},
		"var.def":    {done: true, val: cty.StringVal("default"), exact: str, origin: "default"},
		"var.live":   {done: true, val: cty.StringVal("fixed"), exact: str, origin: "assignment"},
		"var.tuple":  {done: true, val: cty.UnknownVal(cty.Tuple([]cty.Type{str, number})).RefineNotNull()},
		"var.map":    {done: true, val: cty.UnknownVal(cty.Map(str)).RefineNotNull()},
		"var.wait":   {val: cty.StringVal("unresolved"), exact: str},
		"local.obj":  {done: true, val: cty.UnknownVal(shape.WithoutOptionalAttributesDeep()).RefineNotNull(), expr: valuesExpr(t, `var.obj`)},
		"local.copy": {done: true, val: cty.StringVal("default"), expr: valuesExpr(t, `var.def`)},
	}}
	ctx := &hcl.EvalContext{Variables: bindings{
		"each":  cty.ObjectVal(bindings{"key": symbol, "value": cty.StringVal("value")}),
		"count": cty.ObjectVal(bindings{"index": cty.UnknownVal(number)}),
	}}
	for _, tc := range []struct {
		src           string
		advice        bool
		want          cty.Type
		safe, nonNull bool
	}{
		{`var.def`, false, str, true, true},
		{`var.def`, true, str, true, false},
		{`var.live`, true, str, true, true},
		{`local.copy`, true, str, true, false},
		{`var.wait`, false, dynamic, false, false},
		{`var.obj.nest.text`, false, str, true, true},
		{`local.obj.nest.text`, false, str, true, true},
		{`var.obj.nest.missing`, false, dynamic, false, false},
		{`var.map.missing`, false, dynamic, false, false},
		{`var.tuple[0]`, false, str, true, false},
		{`var.tuple[1]`, false, number, true, false},
		{`var.tuple[2]`, false, dynamic, false, false},
		{`var.tuple[0.5]`, false, dynamic, false, false},
		{`var.tuple["0"]`, false, dynamic, false, false},
		{`each.key`, true, str, true, true},
		{`each.value`, true, dynamic, true, false},
		{`each.value`, false, str, true, true},
		{`each.missing`, true, dynamic, false, false},
		{`count.index`, true, number, true, true},
		{`core::length({ x = 1 })`, false, number, true, true},
		{`core::tobool(true)`, false, cty.Bool, true, true},
		{`true ? null : "x"`, false, dynamic, false, false},
		{`true ? "x" : null`, false, dynamic, false, false},
		{`length(["x"]...)`, false, dynamic, false, false},
	} {
		got := m.factsAt(valuesExpr(t, tc.src), ctx, 0, tc.advice)
		if !got.Type.Equals(tc.want) || got.Safe != tc.safe || got.NonNull != tc.nonNull {
			t.Errorf("%s (advice: %t) = %+v, want %#v, safe %t, non-null %t", tc.src, tc.advice, got, tc.want, tc.safe, tc.nonNull)
		}
	}
	for _, tc := range []struct {
		src  string
		want cty.Type
	}{
		{`var.wait`, dynamic},
		{`var.live`, str},
		{`true ? "x" : {a = 1}`, dynamic},
		{`true ? 1 : "x"`, str},
		{`[for k, k in {a = true} : k]`, cty.List(cty.Bool)},
		{`{for k, v in {a = true} : k => v...}`, cty.Map(cty.List(cty.Bool))},
		{`[for k, v in [true] : k]`, cty.List(number)},
		{`core::tostring([1]...)`, dynamic},
		{`core::tostring(null)`, dynamic},
		{`values({"a" = 1, b = 2})`, cty.List(number)},
		{`values({(var.live) = 1})`, cty.List(dynamic)},
	} {
		if got := m.exactType(valuesExpr(t, tc.src), nil, 0); !got.Equals(tc.want) {
			t.Errorf("%s: type %#v, want %#v", tc.src, got, tc.want)
		}
	}
}
