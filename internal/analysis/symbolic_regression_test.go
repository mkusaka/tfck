package analysis

import (
	"fmt"
	"reflect"
	"testing"
)

func TestSymbolicNestedEvaluationOrder(t *testing.T) {
	opt := snapshot(t, `resource "demo" "item" {
  part {
    first = local.a
    second = local.b
  }
}
locals {
  a = upper("a")
  b = upper("b")
}
`)
	want := check(t, opt)
	for range 64 {
		if !reflect.DeepEqual(want, check(t, opt)) {
			t.Fatal("nested attributes resolved dependencies in a different order")
		}
	}
}

func TestKnownInvalidExpansionIsRejectedWithoutDeferral(t *testing.T) {
	// TFCK_KEYS is for unresolved checks, not an extra finding on an
	// expansion the analyzer already rejected with a definite error.
	for _, tc := range []struct{ each, code string }{
		{`["item"]`, "TFCK_EACH"},
		{`toset(["item", null])`, "TFCK_KEY"},
	} {
		opt := snapshot(t, `resource "terraform_data" "item" { for_each = `+tc.each+` }`)
		for _, concrete := range []bool{false, true} {
			opt.Concrete = concrete
			r := check(t, opt)
			if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != tc.code || r.Diagnostics[0].Severity != "error" || r.Diagnostics[0].Certainty != "definite" {
				t.Fatalf("%s (concrete=%t) must be rejected without deferral: %v", tc.code, concrete, r.Diagnostics)
			}
		}
	}
}

func TestSymbolicSetWithNullableKeys(t *testing.T) {
	for _, tc := range []struct {
		each     string
		nullable bool
	}{
		{"var.keys", true},
		{"toset(var.names)", true},
		{"toset([var.label])", true},
		{"toset([upper(var.label)])", false},
		{"toset(keys(var.items))", false},
		{"toset([for k, v in var.items : k])", false},
	} {
		t.Run(tc.each, func(t *testing.T) {
			opt := snapshot(t, `variable "keys" {
  type = set(string)
  nullable = false
}
variable "names" {
  type = list(string)
  nullable = false
}
variable "label" { type = string }
variable "items" {
  type = map(string)
  nullable = false
}
resource "terraform_data" "item" { for_each = `+tc.each+` }
`)
			for _, strict := range []bool{false, true} {
				opt.Strict = strict
				var code string
				if strict && tc.nullable {
					code = "TFCK_NULL_META"
				}
				assertExpansionDiagnostic(t, check(t, opt), "terraform_data.item", code)
			}
		})
	}
}

func TestSymbolicConditionalComprehensionAcrossModule(t *testing.T) {
	opt := snapshot(t, `variable "rules" {
  type = list(object({name = string, allow = list(object({protocol = string}))}))
}
locals {
  rules = [for r in var.rules : {name = r.name, allow = lookup(r, "allow", [])}]
}
module "child" {
  source = "./child"
  rules  = local.rules
}
`)
	opt.Files["child/main.tf"] = []byte(`variable "rules" {
  type = list(object({name = string, allow = list(object({protocol = string}))}))
}
resource "fixture_rules" "rules" {
  for_each = length(var.rules) > 0 ? {for r in var.rules : r.name => r} : {}
  required { cidr = "static" }
  dynamic "ingress" {
    for_each = lookup(each.value, "allow", [])
    content { cidr = ingress.value.protocol }
  }
}`)
	opt.Provider = dynamicSchema(t)
	if r := check(t, opt); len(r.Diagnostics) != 0 {
		t.Fatal(r.Diagnostics)
	}
}

func TestSymbolicMergedKeysAndFlattenedElements(t *testing.T) {
	opt := snapshot(t, `variable "on" { type = bool }
variable "rows" { type = map(list(object({name = string}))) }
locals {
  selected = {for k,v in {added = "value"} : k => v if var.on}
  merged = merge({base = "value"}, local.selected)
  flat = flatten([for rows in var.rows : [for row in rows : {label = row.name}]])
}
resource "fixture_rules" "sample" {
  for_each = {for k,v in local.merged : k => v if var.on}
  required { cidr = "static" }
  dynamic "ingress" {
    for_each = local.flat
    content { cidr = ingress.value.label }
  }
}
`)
	opt.Provider = dynamicSchema(t)
	if r := check(t, opt); len(r.Diagnostics) != 0 {
		t.Fatal(r.Diagnostics)
	}
}

func TestSymbolicFiniteValidation(t *testing.T) {
	for _, tc := range []struct {
		condition string
		nullable  bool
		level     string
	}{
		{`var.flag == true || var.flag == false`, false, ""},
		{`var.flag != true && var.flag != false`, false, "error"},
		{`var.flag == true || var.flag == false`, true, "deferred"},
		{`var.flag != true && var.flag != false && var.flag != null`, true, "error"},
		{`var.flag`, false, "deferred"},
		{`var.flag || var.other`, false, "deferred"},
	} {
		t.Run(tc.condition+fmt.Sprint(tc.nullable), func(t *testing.T) {
			opt := snapshot(t, fmt.Sprintf(`variable "other" { type = bool }
variable "flag" {
  type = bool
  nullable = %t
  validation {
    condition = %s
    error_message = "Input must satisfy the predicate."
  }
}`, tc.nullable, tc.condition))
			r := check(t, opt)
			if tc.level == "" && len(r.Diagnostics) == 0 {
				return
			}
			if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_CONDITION" || r.Diagnostics[0].Severity != tc.level {
				t.Fatal(r.Diagnostics)
			}
		})
	}
}

func TestSymbolicFilteredRepresentative(t *testing.T) {
	const source = `variable "items" {
  type = map(object({ label = string }))
  nullable = false
}
`
	for _, filter := range []string{"false", "sensitive(false)", `v.label != "skip"`} {
		opt := snapshot(t, source)
		opt.Query = fmt.Sprintf(`{ for k, v in var.items : v.lable =>
  v.missing... if %s }`, filter)
		r := check(t, opt)
		if filter == "false" || filter == "sensitive(false)" {
			if r.Errors != 0 || r.Answer == nil || !r.Answer.Known || r.Answer.Sensitive != (filter == "sensitive(false)") {
				t.Fatalf("expected an empty result with filter marks: answer=%+v, findings=%v", r.Answer, r.Diagnostics)
			}
		} else if r.Errors != 2 || r.Diagnostics[0].Certainty != "possible" || r.Diagnostics[1].Certainty != "possible" {
			t.Fatalf("reachable typo must still be a possible error: %v", r.Diagnostics)
		}
	}
}
