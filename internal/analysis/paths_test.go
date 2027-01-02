package analysis

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Terraform plans the forms without a finding with every value that the
// validations permit. The last form is only not understood.
func TestPathConditions(t *testing.T) {
	kind := func(cond string) string {
		return "variable \"kind\" {\ntype = string\nvalidation {\ncondition = " + cond + "\nerror_message = \"m\"\n}\n}\n"
	}
	two, three := kind(`var.kind == "a" || var.kind == "b"`), kind(`contains(["a", "b", "c"], var.kind)`)
	const arms = `
locals { options = var.kind == "a" ? { x = 1 } : var.kind == "b" ? { x = 2 } : null }
resource "terraform_data" "r" { input = local.options["x"] }
`
	systems := kind(`contains(["WIN_A", "WIN_B", "LINUX"], var.kind)`) + `
locals {
  os    = split("_", var.kind)[0]
  isWin = local.os == "WIN"
  names = { WIN_A = "a", WIN_B = "b" }
}
`
	call := func(question string) string {
		return `
variable "items" { type = any }
module "m" {
  source   = "./m"
  for_each = var.items
  settings = each.value
  vault    = can(each.value.` + question + `) ? null : { id = "v" }
}
`
	}
	child := func(typ string) string {
		return `
variable "settings" {` + typ + `}
variable "vault" {}
resource "terraform_data" "r" {
  count = can(var.settings.password) ? 0 : 1
  input = var.vault.id
}
`
	}
	for _, tc := range []struct{ name, source, child, want string }{
		{"the other arms take all values", two + arms, "", ""},
		{"a value is left", three + arms, "", "TFCK_NULL_USE"},
		{"count excludes the value", systems + `resource "terraform_data" "r" {
  count = local.isWin ? 1 : 0
  input = local.names[var.kind]
}`, "", ""},
		{"count permits the value", systems + `resource "terraform_data" "r" {
  count = local.isWin ? 0 : 1
  input = local.names[var.kind]
}`, "", "TFCK_KEY_COVERAGE"},
		{"a precondition excludes the value", systems + `resource "terraform_data" "r" {
  input = local.names[var.kind]
  lifecycle {
    precondition {
      condition     = var.kind != "LINUX"
      error_message = "m"
    }
  }
}`, "", ""},
		{"the callers ask the same", call("password"), child(""), ""},
		{"the callers ask something else", call("secret"), child(""), "TFCK_NULL_USE"},
		{"the input converts the value", call("password"), child(" type = map(string) "), "TFCK_NULL_USE"},
	} {
		opt := snapshot(t, tc.source)
		if tc.child != "" {
			opt.Files["m/main.tf"] = []byte(tc.child)
		}
		var got []string
		for _, d := range check(t, opt).Diagnostics {
			if d.Severity != "deferred" && !slices.Contains(got, d.Code) && d.Code != "TFCK_UNTYPED" {
				got = append(got, d.Code)
			}
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: got %v, want %q", tc.name, got, tc.want)
		}
	}
}

// What impossible rules out must fail for every combination of permitted inputs.
func TestImpossiblePathsProperty(t *testing.T) {
	g := rand.New(rand.NewPCG(1, 7))
	domains := map[string][]cty.Value{
		"a": {cty.StringVal("x"), cty.StringVal("y_1"), cty.StringVal("y_2")},
		"b": {cty.True, cty.False, cty.NullVal(cty.Bool)},
		"c": {cty.StringVal("x"), cty.StringVal("z")},
	}
	locals := map[string]string{"p": `var.a == "x"`, "q": `split("_", var.a)[0]`, "r": `var.b == true ? var.a : var.c`}
	declarations := `
variable "a" {
  type = string
  validation {
    condition     = contains(["x", "y_1", "y_2"], var.a)
    error_message = "m"
  }
}
variable "b" { type = bool }
variable "c" {
  type = string
  validation {
    condition     = var.c == "x" || var.c == "z"
    error_message = "m"
  }
}
variable "open" { type = list(string) }
locals {
`
	for name, text := range locals {
		declarations += name + " = " + text + "\n"
	}
	m := factx2Module(t, snapshot(t, declarations+"}\n"))
	atoms := []string{`var.a == "x"`, `var.a != "y_1"`, "local.p", `local.q == "y"`, `local.r == "x"`, `var.c == "z"`, "var.b == true", "var.b != null", `length(var.open) > 1`, `contains(var.open, var.a)`, "can(var.open[0])", "true"}
	var condition func(int) string
	condition = func(depth int) string {
		switch n := g.IntN(8); {
		case depth == 0 || n < 3:
			return atoms[g.IntN(len(atoms))]
		case n < 4:
			return "!(" + condition(depth-1) + ")"
		case n < 5:
			return "(" + condition(depth-1) + " ? " + condition(depth-1) + " : " + condition(depth-1) + ")"
		}
		return "(" + condition(depth-1) + []string{" && ", " || "}[g.IntN(2)] + condition(depth-1) + ")"
	}
	parse := func(text string) hclsyntax.Expression {
		name := fmt.Sprint("e", len(m.sources), ".tf")
		m.sources[name] = []byte(text)
		e, ds := hclsyntax.ParseExpression([]byte(text), name, hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(text, ds)
		}
		return e
	}
	// holds evaluates a condition with concrete values, without this package's rules.
	holds := func(c pathCondition, text string, vars map[string]cty.Value) bool {
		for range 2 {
			for name, source := range locals {
				text = strings.ReplaceAll(text, "local."+name, "("+source+")")
			}
		}
		e, _ := hclsyntax.ParseExpression([]byte(text), "x", hcl.InitialPos)
		v, ds := e.Value(m.context(e, bindings{"var": cty.ObjectVal(vars)}))
		if ds.HasErrors() || v.IsNull() {
			return true // An error is a finding of its own.
		}
		if c.expands {
			n, _ := v.AsBigFloat().Int64()
			return n > 0 == c.want
		}
		return v.True() == c.want
	}
	excluded := 0
	for range 1000 {
		var path []pathCondition
		var texts []string
		for range 1 + g.IntN(3) {
			text, expands := condition(2), g.IntN(3) == 0
			if expands {
				text += " ? 2 : 0"
			}
			texts = append(texts, text)
			path = append(path, pathCondition{m: m, e: parse(text), want: expands || g.IntN(2) == 0, expands: expands})
		}
		if !impossible(path) {
			continue
		}
		excluded++
		for _, a := range domains["a"] {
			for _, b := range domains["b"] {
				for _, c := range domains["c"] {
					for _, open := range []cty.Value{cty.ListValEmpty(cty.String), cty.ListVal([]cty.Value{a}), cty.ListVal([]cty.Value{cty.StringVal("x"), cty.StringVal("z")})} {
						vars := map[string]cty.Value{"a": a, "b": b, "c": c, "open": open}
						possible := true
						for i, p := range path {
							possible = possible && holds(p, texts[i], vars)
						}
						if possible {
							t.Fatalf("%q with %v is possible for a=%#v b=%#v c=%#v open=%#v", texts, path, a, b, c, open)
						}
					}
				}
			}
		}
	}
	if excluded < 50 {
		t.Errorf("only %d of 1000 paths were excluded", excluded)
	}
}
