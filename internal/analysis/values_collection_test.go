package analysis

import (
	"math/rand/v2"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/zclconf/go-cty/cty"
)

// valuesFits reports whether a value of type got is described by want.
func valuesFits(got, want cty.Type) bool {
	all := func(types []cty.Type, elem cty.Type) bool {
		for _, t := range types {
			if !valuesFits(t, elem) {
				return false
			}
		}
		return true
	}
	values := func(m map[string]cty.Type) (out []cty.Type) {
		for _, t := range m {
			out = append(out, t)
		}
		return out
	}
	switch {
	case want == cty.DynamicPseudoType, got == cty.DynamicPseudoType:
		return true
	case want.IsListType(), want.IsSetType():
		if got.IsTupleType() {
			return all(got.TupleElementTypes(), want.ElementType())
		}
		return (got.IsListType() || got.IsSetType()) && valuesFits(got.ElementType(), want.ElementType())
	case want.IsMapType():
		if got.IsObjectType() {
			return all(values(got.AttributeTypes()), want.ElementType())
		}
		return got.IsMapType() && valuesFits(got.ElementType(), want.ElementType())
	case want.IsObjectType():
		if !got.IsObjectType() {
			return false
		}
		for name, t := range want.AttributeTypes() {
			if !got.HasAttribute(name) || !valuesFits(got.AttributeType(name), t) {
				return false
			}
		}
		return true
	case want.IsTupleType():
		if !got.IsTupleType() || got.Length() != want.Length() {
			return false
		}
		for i, t := range want.TupleElementTypes() {
			if !valuesFits(got.TupleElementType(i), t) {
				return false
			}
		}
		return true
	}
	return got.Equals(want)
}

// The type kept for an unknown collection must describe every concrete result,
// or type errors would be reported for valid configurations.
func TestValuesCollectionTypesMatchEvaluation(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 10))
	words := []string{"a", "b", "c"}
	assign := func() bindings {
		list, set, mapping := []cty.Value{}, []cty.Value{}, map[string]cty.Value{}
		for range rng.IntN(3) + 1 {
			list = append(list, cty.StringVal(words[rng.IntN(3)]))
			set = append(set, cty.StringVal(words[rng.IntN(3)]))
			mapping[words[rng.IntN(3)]] = cty.NumberIntVal(int64(rng.IntN(3)))
		}
		return bindings{"l": cty.ListVal(list), "s": cty.SetVal(set), "m": cty.MapVal(mapping), "b": cty.BoolVal(rng.IntN(2) == 0), "k": cty.StringVal(words[rng.IntN(3)])}
	}
	symbolic := bindings{
		"l": cty.UnknownVal(cty.List(cty.String)), "s": cty.UnknownVal(cty.Set(cty.String)), "m": cty.UnknownVal(cty.Map(cty.Number)),
		"b": cty.UnknownVal(cty.Bool), "k": cty.UnknownVal(cty.String),
	}
	var expr func(int) string
	expr = func(depth int) string {
		leaves := []string{"var.l", "var.s", "var.m", "var.k", "1", `"a"`, "[]", "{}", "null", "[var.k, 1]", "{ a = var.k, b = 1 }"}
		if depth == 0 || rng.IntN(4) == 0 {
			return leaves[rng.IntN(len(leaves))]
		}
		sub := func() string { return expr(depth - 1) }
		source := func() string { return []string{"var.l", "var.s", "var.m", sub()}[rng.IntN(4)] }
		switch rng.IntN(16) {
		case 0:
			// Arms of different element types unify differently when unknown.
			s := []string{"var.l", "var.s", "var.m"}[rng.IntN(3)]
			return "(var.b ? [for v in " + s + " : v] : [for v in " + s + " : v if var.b])"
		case 1:
			return "[for v in " + source() + " : " + []string{"v", "1", "{ x = v }", "[v]", sub()}[rng.IntN(5)] + "]"
		case 2:
			return "[for i, v in " + source() + " : " + []string{"i", "v"}[rng.IntN(2)] + " if v != var.k]"
		case 3:
			return "{ for i, v in " + source() + " : \"k${i}\" => " + []string{"v", "i"}[rng.IntN(2)] + " }"
		case 4:
			return "{ for v in " + source() + " : v => " + sub() + "... }"
		case 5:
			return "concat(" + sub() + ", " + sub() + ")"
		case 6:
			return "merge(" + sub() + ", " + sub() + ")"
		case 7:
			return "flatten([" + sub() + ", " + sub() + "])"
		case 8:
			return "flatten(" + []string{"[for v in var.l : [v]]", "[for v in var.l : var.m]", "[[var.l], var.s]", "[for v in var.l : [for w in var.s : w]]", sub()}[rng.IntN(5)] + ")"
		case 9:
			return []string{"tolist", "toset", "tomap"}[rng.IntN(3)] + "(" + sub() + ")"
		case 10:
			return []string{"var.l", "var.s", "var.m", "var.k", sub()}[rng.IntN(5)] + "[*]"
		case 11:
			return "[" + sub() + ", " + sub() + "]"
		case 12:
			return "{ p = " + sub() + ", q = " + sub() + " }"
		case 13:
			return "[for v in " + source() + " : v if var.b]"
		case 14:
			return "[for v in " + source() + " : v if false]"
		}
		return "{ for v in " + source() + " : var.k => v... if var.b }"
	}
	functions := builtin.Scope(t.TempDir())
	typed := 0
	for range 700 {
		src := expr(3)
		e, ds := hclsyntax.ParseExpression([]byte(src), "x.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(src, ds)
		}
		m := &module{session: &session{ctx: t.Context(), Options: Options{syntaxMemo: &syntaxMemo{}}}, base: &hcl.EvalContext{Functions: functions}}
		ctx := &hcl.EvalContext{Functions: functions, Variables: bindings{"var": cty.ObjectVal(symbolic)}}
		v, ds := m.value(e, ctx, nil, 0, false)
		if ds.HasErrors() {
			continue
		}
		v = m.collectionValue(e, ctx, v, nil, 0, false)
		if v.Type() == cty.DynamicPseudoType {
			continue
		}
		typed++
		for range 15 {
			vars := assign()
			c, ds := e.Value(&hcl.EvalContext{Functions: functions, Variables: bindings{"var": cty.ObjectVal(vars)}})
			if ds.HasErrors() || c.IsNull() {
				continue
			}
			if !valuesFits(c.Type(), v.Type()) {
				t.Fatalf("%s with %#v has type %#v, analysis says %#v", src, vars, c.Type(), v.Type())
			}
		}
	}
	if typed < 120 {
		t.Fatalf("only %d expressions had a type", typed)
	}
}
