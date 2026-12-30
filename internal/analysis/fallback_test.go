package analysis

import (
	"fmt"
	"strings"
	"testing"
)

const fallbackInputs = `variable "maybe" { type = string }
variable "n" {
 type = number
 nullable = false
}
variable "settings" {
 type = object({ label=string, extra=optional(string) })
 nullable = false
}
variable "optional" { type = object({ label=string }) }
variable "names" { type = map(string) }
variable "items" { type = list(string) }
variable "labels" {
 type = map(string)
 nullable = false
}
variable "ports" {
 type = map(number)
 nullable = false
}
`

func TestRedundantFallbacks(t *testing.T) {
	for _, c := range []struct {
		expr, code   string
		mentionsNull bool
	}{
		{`try(null,"missing")`, "TFCK_TRY", true},
		{`try(var.maybe,"missing")`, "TFCK_TRY", true},
		{`try(var.names["x"],var.n,0)`, "TFCK_TRY", false},
		{`can(var.maybe)`, "TFCK_CAN", true},
		{`can(var.optional)`, "TFCK_CAN", true},
		{`try(tonumber("oops"),"ok","unused")`, "TFCK_TRY", false},
		{`coalescelist([],["a"])`, "TFCK_COALESCELIST", false},
		{`coalescelist(["a"],[])`, "TFCK_COALESCELIST", false},
		{`coalescelist(var.items,["a"])`, "", false},
		{`can(lookup(var.labels,"missing","other"))`, "TFCK_CAN", false},
		{`can(lookup(var.labels,"missing",null))`, "TFCK_CAN", false},
		{`can(lookup(var.names,"missing","other"))`, "", false},
		{`can(lookup(var.labels,var.maybe,"other"))`, "", false},
		{`can(lookup(var.ports,"missing",var.maybe))`, "", false},
		{`can(lookup(var.labels,"missing"))`, "", false},
		{`coalesce(var.maybe,"")`, "TFCK_COALESCE", true},
		{`coalesce(var.maybe,null,"")`, "TFCK_COALESCE", true},
		{`coalesce(var.maybe,"","real")`, "", false},
		{`try(var.items[0])`, "TFCK_TRY", false},
		{`can(42)`, "TFCK_CAN", false},
		{`coalesce(var.n,0)`, "TFCK_COALESCE", false},
		{`coalesce("ok","unknown")`, "TFCK_COALESCE", false},
		{`lookup(var.settings,"label","unknown")`, "TFCK_LOOKUP", false},
		{`var.n != null ? var.n : 0`, "TFCK_NULL_BRANCH", false},
		{`null == var.n ? 0 : var.n`, "TFCK_NULL_BRANCH", false},
		{`tostring(var.maybe)`, "TFCK_CONVERSION", false},
		{`tolist(var.items)`, "TFCK_CONVERSION", false},
		{`try(var.names["missing"],"unknown")`, "", false},
		{`try(var.optional.label,"unknown")`, "", false},
		{`can(var.optional.label)`, "", false},
		{`can(var.items[0])`, "", false},
		{`lookup(var.names,"missing","unknown")`, "", false},
		{`lookup(var.settings,"extra","unknown")`, "TFCK_LOOKUP", true},
		{`var.optional != null ? try(var.optional.label, "x") : "x"`, "TFCK_TRY", true},
		{`null == var.optional ? false : can(var.optional.label)`, "TFCK_CAN", true},
		{`var.optional == null ? can(var.optional.label) : false`, "", false},
		{`[var.optional != null ? true : false, can(var.optional.label)]`, "", false},
		{`var.optional != null ? [for var in var.items : can(var.optional.label)] : []`, "", false},
		{`var.optional != null ? (var.maybe != null ? can(var.optional.label) : false) : false`, "TFCK_CAN", true},
		{`coalesce(var.maybe,"unknown")`, "", false},
		{`coalesce("","fallback")`, "", false},
		{`coalesce(1,"fallback")`, "", false},
		{`var.maybe == null ? "fallback" : var.maybe`, "", false},
		{`toset(var.items)`, "", false},
		{`[for var in var.items : try(var.maybe,"unknown")]`, "", false},
	} {
		for _, strict := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/strict=%t", c.expr, strict), func(t *testing.T) {
				opt := snapshot(t, fallbackInputs+"output \"result\" { value = "+c.expr+" }\n")
				opt.Strict = strict
				r := check(t, opt)
				got := ""
				for _, d := range r.Diagnostics {
					switch d.Code {
					case "TFCK_COALESCELIST", "TFCK_TRY", "TFCK_CAN", "TFCK_COALESCE", "TFCK_LOOKUP", "TFCK_NULL_BRANCH", "TFCK_CONVERSION":
						got += d.Code
						if d.Severity != "warning" || c.mentionsNull && !strings.Contains(d.Message, "null") {
							t.Errorf("unexpected warning: %+v", d)
						}
					}
				}
				if r.Errors != 0 || got != c.code {
					t.Errorf("want %q, got %+v", c.code, r.Diagnostics)
				}
			})
		}
	}
}

func TestFallbacksDoNotAssumeARepresentativeEachValue(t *testing.T) {
	opt := snapshot(t, `resource "example" "item" {
 for_each = { first = { name = "present" }, second = {} }
 name = try(each.value.name, "fallback")
 whole = try(each.value, null)
}
`)
	r := check(t, opt)
	var lines []int
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_TRY" || d.Code == "TFCK_HIDDEN_ATTRIBUTE" {
			lines = append(lines, d.Range.Line)
		}
	}
	if r.Errors != 0 || len(lines) != 1 || lines[0] != 4 {
		t.Fatal(r.Diagnostics)
	}
}

func TestFallbacksDoNotAssumeConcreteDefaults(t *testing.T) {
	opt := snapshot(t, `variable "label" {
 type = string
 default = "default"
}
variable "items" {
 type = list(string)
 default = []
}
variable "config" {
 type = object({ name = string })
 default = { name = "default" }
}
locals { alias = var.label }
output "label" { value = coalesce(local.alias, "fallback") }
output "items" { value = try(length(var.items), 0) }
output "name" { value = lookup(var.config, "name", "fallback") }
output "constant" { value = coalesce("fixed", "fallback") }
`)
	opt.Concrete = true
	r := check(t, opt)
	if r.Errors != 0 || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_COALESCE" || r.Diagnostics[0].Range.Line != 17 {
		t.Fatal(r.Diagnostics)
	}
}

func TestConcreteNullDefaultIsOverridable(t *testing.T) {
	opt := snapshot(t, `variable "input" {
 type = string
 default = null
}
output "chosen" { value = var.input != null ? var.input : "fallback" }
`)
	opt.Concrete = true
	r := check(t, opt)
	if len(r.Diagnostics) != 0 {
		t.Fatalf("overridable default generated diagnostics: %+v", r.Diagnostics)
	}
}
