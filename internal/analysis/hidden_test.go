package analysis

import (
	"fmt"
	"strings"
	"testing"
)

func TestHiddenAttribute(t *testing.T) {
	const config = `variable "o" { type = object({ name = string, nested = optional(object({ name = string })) }) }
variable "items" { type = map(object({ name = string })) }
variable "loose" { default = { name = "example" } }
variable "labels" { type = map(string) }
variable "on" { type = bool }
locals {
  exact = { name = var.o.name }
  maybe = var.on ? { name = "a" } : { nmae = "b", name = "b" }
  decoded = jsondecode("{\"name\":\"a\"}")
  alias = var.loose
}
`
	for _, tc := range []struct {
		expr, token string
	}{
		{`try(var.o.nmae, null)`, "nmae"},
		{`can(var.o.nmae)`, "nmae"},
		{`try(var.o.nmae, var.o.name)`, "nmae"},
		{`try(var.o.nested.nmae, null)`, "nmae"},
		{`try((local.exact).nmae, null)`, "nmae"},
		{`can(var.o["nmae"])`, `["nmae"]`},
		{`lookup(var.o, "nmae", "z")`, `"nmae"`},
		{`[for v in var.items : try(v.nmae, null)]`, "nmae"},
		{`[for v in var.items : lookup(v, "nmae", "z")]`, `"nmae"`},
		{`[for v in values(var.items) : [for inner in [v] : can(inner.nmae)]]`, "nmae"},
		{`[for var in [1] : can(var.o.nmae)]`, ""},
		{`[for v in [{name = "a"}, {nmae = "b"}] : can(v.nmae)]`, ""},
		{`try(var.loose.nmae, null)`, ""},
		{`can(local.alias.nmae)`, ""},
		{`can(local.decoded.nmae)`, ""},
		{`can(sensitive({ private = "example" }).nmae)`, ""},
		{`can(local.maybe.nmae)`, ""},
		{`try(var.labels.nmae, null)`, ""},
		{`lookup(var.labels, "nmae", "z")`, ""},
		{`lookup(var.o, var.o.name, "z")`, ""},
		{`try(var.o.name, null)`, ""},
		{`try(var.o.nested, null)`, ""},
	} {
		for _, strict := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/strict=%t", tc.expr, strict), func(t *testing.T) {
				line := `output "result" { value = ` + tc.expr + ` }`
				opt := snapshot(t, config+line+"\n")
				opt.Strict = strict
				assertHiddenAttribute(t, check(t, opt), line, tc.token)
			})
		}
	}
	opt := snapshot(t, `variable "loose" { default = { name = "example" } }
locals { result = can(var.loose.nmae) }`)
	opt.Concrete = true
	assertHiddenAttribute(t, check(t, opt), "", "")
}

func assertHiddenAttribute(t *testing.T, report Report, line, token string) {
	t.Helper()
	if report.Errors != 0 {
		t.Fatalf("unexpected errors: %+v", report.Diagnostics)
	}
	n := 0
	for _, d := range report.Diagnostics {
		if d.Code != "TFCK_HIDDEN_ATTRIBUTE" {
			continue
		}
		n++
		col := strings.Index(line, token) + 1
		if token == "" || d.Severity != "warning" || !strings.Contains(d.Message, "nmae") || d.Actual != "nmae" || d.Suggestion != "name" || d.Range.Column != col || d.Range.EndColumn != col+len(token) {
			t.Errorf("unexpected hidden-attribute diagnostic: %+v", d)
		}
	}
	want := 0
	if token != "" {
		want = 1
	}
	if n != want {
		t.Errorf("wanted %d hidden-attribute warnings at %q, got %+v", want, token, report.Diagnostics)
	}
}

func TestHiddenAttributeSuggestion(t *testing.T) {
	opt := snapshot(t, `variable "o" { type = object({ lame = string, name = string }) }
locals {
  close = can(var.o.nam)
  distant = can(var.o.unrelated)
}`)
	r := check(t, opt)
	if r.Errors != 0 || len(r.Diagnostics) != 2 || r.Diagnostics[0].Suggestion != "name" || r.Diagnostics[1].Suggestion != "" {
		t.Fatalf("expected only a close suggestion: %+v", r.Diagnostics)
	}
}

func TestHiddenAttributeInInstancesAndOutputs(t *testing.T) {
	for _, tc := range []struct{ coll, note string }{
		{`var.items`, "nmae"},
		{`{ a = { name = "a" }, b = { name = "b" } }`, "nmae"},
		{`{ a = { name = "a" }, b = { nmae = "b" } }`, ""},
		{`{ for k, v in var.items : k => { name = v.name } }`, "nmae"},
	} {
		t.Run(tc.coll, func(t *testing.T) {
			line := ` name = try(each.value.nmae, "z")`
			opt := snapshot(t, `variable "items" { type = map(object({name = string})) }
resource "example" "sample" {
 for_each = `+tc.coll+"\n"+line+"\n}")
			assertHiddenAttribute(t, check(t, opt), line, tc.note)
		})
	}
	line := `output "result" { value = try(module.child.result.nmae, null) }`
	opt := childSnapshot(t, "module \"child\" { source = \"./child\" }\n"+line)
	opt.Files["child/main.tf"] = []byte(`variable "o" {
 type = object({ name = string })
 default = { name = "example" }
}
output "result" { value = var.o }`)
	assertHiddenAttribute(t, check(t, opt), line, "nmae")
}
