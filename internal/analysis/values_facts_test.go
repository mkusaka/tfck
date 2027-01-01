package analysis

import (
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/zclconf/go-cty/cty"
)

// Facts must hold for every value that an unknown input can take.
func TestValuesFactsMatchEvaluation(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	object := cty.Object(map[string]cty.Type{"a": cty.String, "l": cty.List(cty.String)})
	candidates := map[string][]cty.Value{
		"s": {cty.NullVal(cty.String), cty.StringVal(""), cty.StringVal("x")},
		"n": {cty.NullVal(cty.Number), cty.NumberIntVal(0), cty.NumberIntVal(2)},
		"b": {cty.NullVal(cty.Bool), cty.True, cty.False},
		"o": {
			cty.NullVal(object),
			cty.ObjectVal(bindings{"a": cty.NullVal(cty.String), "l": cty.NullVal(cty.List(cty.String))}),
			cty.ObjectVal(bindings{"a": cty.StringVal(""), "l": cty.ListValEmpty(cty.String)}),
			cty.ObjectVal(bindings{"a": cty.StringVal("x"), "l": cty.ListVal([]cty.Value{cty.StringVal("y")})}),
		},
	}
	functions := builtin.Scope(t.TempDir())
	var expr func(int) string
	expr = func(depth int) string {
		leaves := []string{"var.s", "var.n", "var.b", "var.o", "var.o.a", "var.o.l", `var.o["a"]`, "null", "true", "1", `""`, `"x"`, `"${var.s}"`, "var.o.l[0]"}
		if depth == 0 || rng.IntN(3) == 0 {
			return leaves[rng.IntN(len(leaves))]
		}
		sub := func() string { return expr(depth - 1) }
		switch rng.IntN(8) {
		case 0:
			return "(" + sub() + ")"
		case 1:
			return sub() + " ? " + sub() + " : " + sub()
		case 2:
			return "{ k = " + sub() + ", \"q\" = " + sub() + " }"
		case 3:
			return "[" + sub() + ", " + sub() + "]"
		case 4:
			return "[" + sub() + "][" + strconv.Itoa(rng.IntN(2)) + "]"
		}
		name := []string{"length", "sensitive", "tostring", "tonumber", "tobool", "core::tostring"}[rng.IntN(6)]
		return name + "(" + sub() + ")"
	}
	safe, nonNull := 0, 0
	for range 2000 {
		items := map[string]*decl{}
		for name, values := range candidates {
			d := &decl{done: true, val: cty.UnknownVal(values[len(values)-1].Type())}
			switch rng.IntN(5) {
			case 4:
				d.val, d.nonNull = d.val.RefineNotNull(), false
			case 0:
				d.val = values[rng.IntN(len(values))]
			case 1:
				d.nonNull = true
			}
			items["var."+name] = d
		}
		m := &module{session: &session{}, items: items}
		src := expr(3)
		e, ds := hclsyntax.ParseExpression([]byte(src), "x.tf", hcl.InitialPos)
		if ds.HasErrors() {
			continue // A conditional used as an operand of another one may not parse.
		}
		f := m.factsAt(e, nil, 0, false)
		if !f.Safe && !f.NonNull && !f.Null && !f.NonEmpty {
			continue
		}
		for range 12 {
			vars := bindings{}
			for name, values := range candidates {
				d := items["var."+name]
				switch {
				case d.val.IsKnown():
					vars[name] = d.val
				case d.nonNull || d.val.Range().DefinitelyNotNull():
					vars[name] = values[1+rng.IntN(len(values)-1)]
				default:
					vars[name] = values[rng.IntN(len(values))]
				}
			}
			v, ds := e.Value(&hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(vars)}, Functions: functions})
			if ds.HasErrors() {
				if f.Safe {
					t.Fatalf("%s with %#v: safe, but %s", src, vars, ds)
				}
				continue
			}
			if f.Safe {
				safe++
				if f.Type != cty.DynamicPseudoType && !v.Type().Equals(f.Type) && !v.Type().HasDynamicTypes() && !f.Type.HasDynamicTypes() {
					t.Fatalf("%s with %#v: type %#v, facts say %#v", src, vars, v.Type(), f.Type)
				}
			}
			if f.NonNull {
				nonNull++
			}
			if f.NonNull && v.IsNull() || f.Null && !v.IsNull() || f.NonEmpty && v.RawEquals(cty.StringVal("")) {
				t.Fatalf("%s with %#v = %#v, facts %+v", src, vars, v, f)
			}
		}
	}
	if safe < 100 || nonNull < 100 {
		t.Fatalf("too few facts: %d safe, %d non-null", safe, nonNull)
	}
}
