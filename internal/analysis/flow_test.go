package analysis

import (
	"slices"
	"strings"
	"testing"
)

const flowInputs = `variable "l" { type = list(string) }
variable "m" { type = map(string) }
variable "n" { type = number }
variable "t" { type = string }
variable "any" { type = any }
variable "free" {}
variable "o" { type = object({ tags = optional(map(string), {}) }) }
variable "p" { type = object({ d = optional(number) }) }
variable "i" { type = map(object({ tags = optional(map(string)), l = list(string) })) }
variable "env" {
  type = string
  validation {
    condition     = contains(["dev", "stg", "prod"], var.env)
    error_message = "Choose an environment."
  }
}
locals {
  copy = { for k, v in var.i : k => v }
  made = { for k, v in var.i : k => [for x in v.l : x] }
  size = { dev = 1, prod = 2 }
  full = { dev = 1, stg = 1, prod = 2 }
}
`

// The equality rows were compared with a Terraform 1.15.0 plan.
func TestFlow(t *testing.T) {
	for _, tc := range []struct{ expr, code, detail string }{
		{`var.l == []`, "TFCK_COMPARE", "length(var.l) == 0"},
		{`[] != var.l`, "TFCK_COMPARE", "length(var.l) > 0"},
		{`var.l == ["a"]`, "TFCK_COMPARE", ""},
		{`var.m == {}`, "TFCK_COMPARE", "length(var.m) == 0"},
		{`var.o.tags == {}`, "TFCK_COMPARE", "length(var.o.tags) == 0"},
		{`var.p == {}`, "TFCK_COMPARE", ""},
		{`var.n == "5"`, "TFCK_COMPARE", ""},
		{`var.t == true`, "TFCK_COMPARE", ""},
		{`[for k, v in var.i : v.tags != {}]`, "TFCK_COMPARE", "length(v.tags) > 0"},
		{`[for v in values(local.copy) : v.l == []]`, "TFCK_COMPARE", "length(v.l) == 0"},
		{`var.env == "prd" ? 1 : 2`, "TFCK_COMPARE", "prod"},
		{`local.size[var.env]`, "TFCK_KEY_COVERAGE", ""},
		// Tuples and objects made by expressions can equal a constructor.
		{`[for v in local.made : v == []]`, "", ""},
		{`[for x in var.l : x] == []`, "", ""},
		{`var.any == [] || var.free == {}`, "", ""},
		{`var.n == 5 && var.t == "5" && var.l == null`, "", ""},
		{`[for l in ["x"] : l == "x"]`, "", ""},
		{`var.env == "prod"`, "", ""},
		{`local.full[var.env]`, "", ""},
		{`try(local.size[var.env], 0)`, "", ""},
		{`var.env == "stg" ? 0 : local.size[var.env]`, "", ""},
		{`lookup(local.size, var.env, 0)`, "", ""},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			r := check(t, snapshot(t, flowInputs+"output \"x\" { value = "+tc.expr+" }\n"))
			var got []Diagnostic
			for _, d := range r.Diagnostics {
				if d.Code == "TFCK_EVAL" {
					t.Fatal(d)
				}
				if d.Code == "TFCK_COMPARE" || d.Code == "TFCK_KEY_COVERAGE" {
					got = append(got, d)
				}
			}
			if tc.code == "" && len(got) == 0 {
				return
			}
			if len(got) != 1 || got[0].Code != tc.code || got[0].Severity != "warning" || got[0].Suggestion != tc.detail {
				t.Fatal(got)
			}
		})
	}
	r := check(t, snapshot(t, flowInputs+`resource "terraform_data" "x" {
  for_each = local.copy
  input    = each.value.tags != {} ? 1 : 2
}
`))
	if !slices.ContainsFunc(r.Diagnostics, func(d Diagnostic) bool {
		return d.Code == "TFCK_COMPARE" && strings.HasSuffix(d.Message, "always true")
	}) {
		t.Fatal(r.Diagnostics)
	}
}

func TestDefaultAgainstValidation(t *testing.T) {
	for _, tc := range []struct {
		def, cond, extra string
		want             bool
	}{
		{"5", "var.x > 10", "", true},
		{"50", "var.x > 10", "", false},
		{"null", "var.x == null || var.x > 10", "", false},
		{"5", "var.x > var.min", "", false},
		{"5", "var.x > 10", "sensitive = true", false},
	} {
		r := check(t, snapshot(t, `variable "min" { type = number }
variable "x" {
  type    = number
  default = `+tc.def+`
  `+tc.extra+`
  validation {
    condition     = `+tc.cond+`
    error_message = "Invalid."
  }
}
`))
		got := slices.ContainsFunc(r.Diagnostics, func(d Diagnostic) bool { return d.Code == "TFCK_DEFAULT_INVALID" })
		if got != tc.want || r.Errors != 0 {
			t.Fatal(tc, r.Diagnostics)
		}
	}
}

func TestOptionalUse(t *testing.T) {
	const inputs = `variable "x" {
  type = object({
    net  = optional(object({ id = string, sub = optional(object({ n = number })) }))
    def  = optional(object({ id = optional(string) }), {})
    must = object({ id = string })
  })
}
variable "checked" {
  type = object({ net = optional(object({ id = string })) })
  validation {
    condition     = var.checked.net != null
    error_message = "Required."
  }
}
`
	for _, tc := range []struct {
		source string
		want   int
	}{
		{`output "x" { value = var.x.net.id }`, 1},
		{`output "x" { value = "x-${var.x.net.sub.n}" }`, 1},
		{`resource "terraform_data" "x" { input = var.x.net.id }`, 1},
		{`output "x" { value = [var.x.def.id, var.x.must.id, var.x.net, var.checked.net.id] }`, 0},
		{`output "x" { value = [try(var.x.net.id, null), var.x.net != null ? var.x.net.id : "", var.x.net[*].id] }`, 0},
		{`output "x" { value = var.x.net != null && var.x.net.id == "a" }`, 0},
		{"resource \"terraform_data\" \"x\" {\n  count = var.x.net != null ? 1 : 0\n  input = var.x.net.id\n}", 0},
		{"resource \"example\" \"x\" {\n  dynamic \"net\" {\n    for_each = var.x.net != null ? [1] : []\n    content {\n      id = var.x.net.id\n    }\n  }\n}", 0},
	} {
		got := 0
		for _, d := range check(t, snapshot(t, inputs+tc.source+"\n")).Diagnostics {
			if d.Code == "TFCK_OPTIONAL_USE" && d.Severity == "warning" {
				got++
			}
		}
		if got != tc.want {
			t.Errorf("%s: got %d warnings, want %d", tc.source, got, tc.want)
		}
	}
}
