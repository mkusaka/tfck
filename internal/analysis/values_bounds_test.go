package analysis

import (
	"math/rand/v2"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/zclconf/go-cty/cty"
)

// Bounds must contain the length of every successful, non-null result,
// whatever the unknown inputs are.
func TestValuesCollectionBoundsMatchEvaluation(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	strs := func() cty.Value {
		n := rng.IntN(4)
		if n == 0 {
			return cty.ListValEmpty(cty.String)
		}
		out := make([]cty.Value, n)
		for i := range out {
			out[i] = cty.StringVal([]string{"a", "b", "c"}[rng.IntN(3)])
		}
		return cty.ListVal(out)
	}
	assign := func() bindings {
		list := strs()
		set := cty.SetValEmpty(cty.String)
		if s := strs(); s.LengthInt() > 0 {
			set = cty.SetVal(s.AsValueSlice())
		}
		m := cty.MapValEmpty(cty.String)
		if rng.IntN(2) == 0 {
			m = cty.MapVal(bindings{"a": cty.StringVal("x"), "b": cty.StringVal("x")})
		}
		out := bindings{"l": list, "s": set, "m": m, "b": cty.BoolVal(rng.IntN(2) == 0), "k": cty.StringVal([]string{"a", "b", "z"}[rng.IntN(3)])}
		if rng.IntN(5) == 0 {
			out["l"] = cty.NullVal(list.Type())
		}
		if rng.IntN(5) == 0 {
			out["s"] = cty.NullVal(set.Type())
		}
		return out
	}
	unknown := bindings{
		"l": cty.UnknownVal(cty.List(cty.String)), "s": cty.UnknownVal(cty.Set(cty.String)), "m": cty.UnknownVal(cty.Map(cty.String)),
		"b": cty.UnknownVal(cty.Bool), "k": cty.UnknownVal(cty.String),
	}
	var expr func(int) string
	expr = func(depth int) string {
		leaves := []string{"var.l", "var.s", "var.m", "[]", "[var.k]", `["a", "b"]`, `["a", "a", var.k]`, `{ a = "x" }`, `{ a = "x", b = var.k }`, "null", "local.two", "local.maybe", "local.set", "local.either"}
		if depth == 0 || rng.IntN(3) == 0 {
			return leaves[rng.IntN(len(leaves))]
		}
		sub := func() string { return expr(depth - 1) }
		cond := []string{"var.b", "true", "false", "var.k == \"a\""}[rng.IntN(4)]
		switch rng.IntN(15) {
		case 0:
			return "(" + cond + " ? " + sub() + " : " + sub() + ")"
		case 1:
			return "concat(" + sub() + ", " + sub() + ")"
		case 2:
			return "tolist(" + sub() + ")"
		case 3:
			return "toset(" + sub() + ")"
		case 4:
			return "core::toset(" + sub() + ")"
		case 5:
			return "values(" + sub() + ")"
		case 6:
			return "keys(" + sub() + ")"
		case 7:
			return "[for v in " + sub() + " : v]"
		case 8:
			return "[for v in " + sub() + " : v if v != var.k]"
		case 9:
			return "{ for v in " + sub() + " : v => 1... }"
		case 10:
			return "lookup(" + []string{"var.m", `{ a = [], b = ["x", "y"] }`, `{ a = ["x"], (var.k) = [] }`, `{ a = [], "a" = ["x"] }`, `{ a = local.either, b = var.l }`, `{ a = var.l, (var.k) = local.either }`}[rng.IntN(6)] +
				", " + []string{"var.k", `"a"`, `"z"`}[rng.IntN(3)] + ", " + expr(0) + ")"
		case 11:
			return "try(" + sub() + ", " + sub() + ")"
		case 12:
			// internal/builtin keeps the shape of an argument that may be null,
			// or that precedes one of unknown type, so only leaves are used.
			plain := []string{"var.l", "var.s", "[]", "null", "local.maybe"}
			return "coalesce(" + plain[rng.IntN(5)] + ", " + plain[rng.IntN(5)] + ")"
		case 13:
			return []string{"var.l", "var.k", "var.b ? var.k : null", "local.two", "var.s", "{ a = 1 }"}[rng.IntN(6)] + "[*]"
		}
		return "sensitive(" + sub() + ")"
	}
	functions := builtin.Scope(t.TempDir())
	locals := map[string]string{"two": `["a", var.k]`, "maybe": `var.b ? ["a"] : []`, "set": `toset(["b", "a"])`, "either": `var.b ? ["a", "b"] : ["c"]`}
	parse := func(src string) hcl.Expression {
		e, ds := hclsyntax.ParseExpression([]byte(src), "x.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(src, ds)
		}
		return e
	}
	evalContext := func(vars bindings) *hcl.EvalContext {
		ctx := &hcl.EvalContext{Functions: functions, Variables: bindings{"var": cty.ObjectVal(vars)}}
		values := bindings{}
		for name, src := range locals {
			v, ds := parse(src).Value(ctx)
			if ds.HasErrors() {
				t.Fatal(src, ds)
			}
			values[name] = v
		}
		ctx.Variables["local"] = cty.ObjectVal(values)
		return ctx
	}
	symbolic := evalContext(unknown)
	items := map[string]*decl{}
	for name := range unknown {
		items["var."+name] = &decl{done: true, val: unknown[name]}
	}
	for name, src := range locals {
		items["local."+name] = &decl{done: true, expr: parse(src), val: symbolic.Variables["local"].GetAttr(name)}
	}
	narrowed := 0
	for range 500 {
		src := expr(3)
		e := parse(src)
		v, ds := e.Value(symbolic)
		if ds.HasErrors() {
			continue
		}
		m := &module{session: &session{ctx: t.Context(), Options: Options{syntaxMemo: &syntaxMemo{}}}, base: &hcl.EvalContext{Functions: functions}, items: items}
		b := m.collectionBounds(e, nil, v)
		if b.lower == 0 && b.upper == valueBounds(cty.DynamicVal).upper {
			continue
		}
		narrowed++
		for range 20 {
			vars := assign()
			got, ds := e.Value(evalContext(vars))
			got, _ = got.UnmarkDeep()
			if ds.HasErrors() || got.IsNull() || !got.IsWhollyKnown() || !got.CanIterateElements() {
				continue
			}
			if n := got.LengthInt(); n < b.lower || n > b.upper {
				t.Fatalf("%s with %#v has %d elements, outside [%d,%d]", src, vars, n, b.lower, b.upper)
			}
		}
	}
	if narrowed < 150 {
		t.Fatalf("only %d expressions had bounds", narrowed)
	}
}
