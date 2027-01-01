package analysis

import (
	"fmt"
	"slices"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
)

func valuesCodes(r Report) []string {
	out := []string{}
	for _, d := range r.Diagnostics {
		out = append(out, d.Code)
	}
	return out
}

// What try and can keep of the type and nullness of an unknown result.
func TestValuesTryAndCanRefinement(t *testing.T) {
	for _, tc := range []struct {
		expr           string
		typed, nonNull bool
	}{
		{"var.s", true, true},
		{"local.alias", true, true},
		{`try(var.s, "z")`, true, true},
		{`try(var.n, "z")`, true, false},
		{`try(var.m.x, "z")`, true, false},
		{`try(var.m["k"], "z")`, true, false},
		{`core::try(var.s, var.t)`, true, true},
		{"can(var.m.x)", true, true},
		{"core::can(var.m.x)", true, true},
		{"try(var.m.x, 0)", false, false},
		{"try(var.m.x, var.t)", false, false},
		{`try(var.m.x, "a", "z")`, false, false},
		{"try([var.m.x]...)", false, false},
		{"try(var.m.x, null)", false, false},
		{`try(var.u, "z")`, false, false},
		{`try(upper(var.u), "z")`, false, false},
	} {
		got := valuesCodes(check(t, snapshot(t, fmt.Sprintf(`
variable "m" { type = map(string) }
variable "s" {
  type     = string
  nullable = false
}
variable "t" { type = string }
variable "n" { type = number }
variable "u" { type = any }
locals {
  alias = var.s
  v     = %s
}
resource "terraform_data" "x" {
  input = local.v.foo
  lifecycle {
    precondition {
      condition     = local.v != null
      error_message = "x"
    }
  }
}
`, tc.expr))))
		// Only a known primitive type has no attribute foo, and only a value
		// that cannot be null settles the comparison with null.
		if typed := slices.Contains(got, "TFCK_EXPRESSION"); typed != tc.typed {
			t.Errorf("%s: typed = %t, findings %v", tc.expr, typed, got)
		}
		if nonNull := !slices.Contains(got, "TFCK_CONDITION"); nonNull != tc.nonNull {
			t.Errorf("%s: non-null = %t, findings %v", tc.expr, nonNull, got)
		}
	}
}

// A suppression is not called useless when its line could not be evaluated.
func TestValuesUnusedIgnoreNeedsKnownExpression(t *testing.T) {
	for value, want := range map[string]bool{"var.k": false, `"a"`: true} {
		got := valuesCodes(check(t, snapshot(t, fmt.Sprintf(`
variable "k" { type = string }
locals {
  # tfck:ignore TFCK_DUPLICATE_KEY
  v = { (%s) = 1, b = 2 }
}
output "v" { value = local.v }
`, value))))
		if slices.Contains(got, "TFCK_IGNORE") != want {
			t.Errorf("%s: %v", value, got)
		}
	}
}

// A result means that the condition has it for every boolean, and for null if
// that is allowed.
func TestValuesFiniteBoolCondition(t *testing.T) {
	for _, src := range []string{
		"var.x", "!var.x", "var.x || !var.x", "var.x && !var.x", "var.x == var.x", "var.x != var.x", "var.x == null", "var.x != null || var.x",
		"var.x || true", "(var.x) && false", "var.x == true || var.x == false", "true",
		"var.y || true", "var.x.a || true", "!!var.x || var.y", "var.x == 1", "-var.x", "length([var.x]) > 0", "var.x > var.x",
	} {
		e := valuesExpr(t, src)
		for _, nonNull := range []bool{true, false} {
			got := finiteBoolCondition(e, "x", nonNull)
			if !got.IsKnown() {
				continue
			}
			values := []cty.Value{cty.True, cty.False}
			if !nonNull {
				values = append(values, cty.NullVal(cty.Bool))
			}
			for _, v := range values {
				c, ds := e.Value(&hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(bindings{"x": v, "y": cty.False})}})
				if ds.HasErrors() || !c.RawEquals(got) {
					t.Errorf("%s (non-null %t) = %#v, but %#v gives %#v %s", src, nonNull, got, v, c, ds)
				}
			}
		}
	}
	for src, want := range map[string]cty.Value{"var.x || !var.x": cty.True, "var.x && !var.x": cty.False, "var.x == var.x": cty.True} {
		if got := finiteBoolCondition(valuesExpr(t, src), "x", true); !got.RawEquals(want) {
			t.Errorf("%s = %#v, want %#v", src, got, want)
		}
	}
}

func TestValuesReferencesInput(t *testing.T) {
	for src, want := range map[string]bool{
		"var.x > 0": true, "var.x > 0 && var.x.a": true, "true": false, "var.x > var.y": false,
		"local.x > 0": false, "var > 0": false, `var["x"]`: false,
	} {
		if got := referencesInput(valuesExpr(t, src), "x"); got != want {
			t.Errorf("%s = %t", src, got)
		}
	}
}

// Which part of a collection a dynamic index or a splat reads.
func TestValuesIndexedTraversals(t *testing.T) {
	for src, want := range map[string]string{
		"module.m[var.k]":         "[?]",
		"module.m[var.k].a.b":     "[?].a.b",
		"(module.m)[var.k].a":     "[?].a",
		"module.m[*].a.b":         "[*].a.b",
		"module.m[*]":             "[*]",
		"module.m[*].a[var.k].b":  "[*]",
		"[module.m[var.k].a, 1]":  "[?].a",
		"{ a = module.m[var.k] }": "[?]",
	} {
		got := ""
		for _, tr := range indexedTraversals(valuesExpr(t, src)) {
			for _, step := range tr {
				switch s := step.(type) {
				case hcl.TraverseIndex:
					if s.Key == cty.NilVal {
						got += "[?]"
					} else {
						got += "[*]"
					}
				case hcl.TraverseAttr:
					got += "." + s.Name
				}
			}
		}
		if got != want {
			t.Errorf("%s = %q, want %q", src, got, want)
		}
	}
}
