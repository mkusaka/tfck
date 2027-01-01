package analysis

import (
	"math/rand/v2"
	"strconv"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
)

func valuesHolds(t *testing.T, expr hcl.Expression, v cty.Value) bool {
	t.Helper()
	got, ds := expr.Value(&hcl.EvalContext{
		Variables: map[string]cty.Value{"var": cty.ObjectVal(map[string]cty.Value{"x": v, "y": v})},
		Functions: map[string]function.Function{"contains": stdlib.ContainsFunc, "floor": stdlib.FloorFunc},
	})
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	return got.True()
}

func valuesExpr(t *testing.T, src string) hcl.Expression {
	t.Helper()
	e, ds := hclsyntax.ParseExpression([]byte(src), "x.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatalf("%s: %s", src, ds)
	}
	return e
}

// An accepted condition must describe exactly the values for which it is true.
func TestValuesDomainMatchesCondition(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	pick := func(s ...string) string { return s[rng.IntN(len(s))] }
	var number, text func(int) string
	number = func(depth int) string {
		if depth > 0 && rng.IntN(2) == 0 {
			return "(" + number(depth-1) + " && " + number(depth-1) + ")"
		}
		lhs, op, rhs := "var.x", pick("<", "<=", ">", ">=", "=="), strconv.Itoa(rng.IntN(11)-5)
		if rng.IntN(8) == 0 {
			return pick("var.x == floor(var.x)", "floor(var.x) == var.x")
		}
		if rng.IntN(2) == 0 {
			lhs, rhs = rhs, lhs
		}
		return lhs + " " + op + " " + rhs
	}
	text = func(depth int) string {
		quoted := func() string { return strconv.Quote(pick("a", "b", "c", "d")) }
		if depth > 0 {
			switch rng.IntN(4) {
			case 0:
				return "(" + text(depth-1) + " && " + text(depth-1) + ")"
			case 1:
				return "(" + text(0) + " || " + text(0) + ")"
			}
		}
		switch rng.IntN(3) {
		case 0:
			return "var.x == " + quoted()
		case 1:
			return quoted() + " == var.x"
		}
		return "contains([" + quoted() + ", " + quoted() + "], var.x)"
	}
	for range 400 {
		src := number(2)
		e := valuesExpr(t, src)
		d := newDomain("var.x")
		if !d.intersect(e, cty.Number) {
			t.Fatalf("%s was not understood", src)
		}
		for n := int64(-8); n <= 8; n++ {
			if got, want := n >= d.lower && n <= d.upper, valuesHolds(t, e, cty.NumberIntVal(n)); got != want {
				t.Fatalf("%s: %d in [%d,%d] = %t, want %t", src, n, d.lower, d.upper, got, want)
			}
		}
		// Every reported endpoint needs a source range.
		if d.lower <= d.upper && ((d.lower > minInt64) != (d.lowerAt.Filename != "") || (d.upper < maxInt64) != (d.upperAt.Filename != "")) {
			t.Fatalf("%s: [%d,%d] at %v, %v", src, d.lower, d.upper, d.lowerAt, d.upperAt)
		}

		src = text(2)
		e = valuesExpr(t, src)
		d = newDomain("var.x")
		if !d.intersect(e, cty.String) {
			t.Fatalf("%s was not understood", src)
		}
		for _, s := range []string{"a", "b", "c", "d", "e"} {
			if _, got := d.choices[s]; got != valuesHolds(t, e, cty.StringVal(s)) {
				t.Fatalf("%s: choice %q = %t", src, s, got)
			}
		}
	}
}

// Anything else could permit values that the domain would not show.
func TestValuesDomainRejectsOtherConditions(t *testing.T) {
	number := []string{
		"var.x > 1 || var.x < 5", "var.x != 3", "var.x + 1", "var.x > 1.5", "var.x > var.y", "var.y > 1", "var.x > -var.y",
		"var.x > !true", "var.x > null", "var.x > \"1\"", "var.x > -\"a\"", "var.x > 1 && var.x != 2", "var.x != 2 && var.x > 1",
		"var.x == floor(var.y)", "var.x > floor(var.x)", "var.x == ceil(var.x)", "var.x == floor(var.x...)",
		"contains([1], var.x)", "true", "!(var.x > 1)",
	}
	for _, src := range number {
		d := newDomain("var.x")
		if d.intersect(valuesExpr(t, src), cty.Number) {
			t.Errorf("%s: accepted as [%d,%d]", src, d.lower, d.upper)
		}
	}
	text := []string{
		"var.x != \"a\"", "var.x > \"a\"", "var.x == var.y", "var.y == \"a\"", "var.x == 1", "var.x == \"a${var.y}\"",
		"var.x == \"a\" || var.y == \"b\"", "var.y == \"b\" || var.x == \"a\"", "var.x == \"a\" && length(var.x) > 0",
		"contains([\"a\"], var.y)", "contains(var.y, var.x)", "contains([var.y], var.x)", "contains([\"a\"], var.x...)",
		"strcontains([\"a\"], var.x)", "contains([\"a\"])", "can(var.x)", "true", "!(var.x == \"a\")",
	}
	for _, src := range text {
		d := newDomain("var.x")
		if d.intersect(valuesExpr(t, src), cty.String) {
			t.Errorf("%s: accepted as %v", src, d.choices)
		}
	}
}
