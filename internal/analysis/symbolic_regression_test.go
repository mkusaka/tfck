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
	for _, each := range []string{"var.keys", `toset([var.label])`, `toset([upper(var.label)])`} {
		opt := snapshot(t, `variable "keys" {
  type = set(string)
  nullable = false
}
variable "label" { type = string }
resource "terraform_data" "item" { for_each = `+each+` }
`)
		if each == `toset([upper(var.label)])` {
			assertExpansionDiagnostic(t, check(t, opt), "terraform_data.item", "")
		} else {
			assertExpansionDiagnostic(t, check(t, opt), "terraform_data.item", "TFCK_KEYS")
		}
	}
}

func TestSymbolicFilteredRepresentative(t *testing.T) {
	const source = `variable "items" {
  type = map(object({ label = string }))
  nullable = false
}
output "filtered" { value = { for k, v in var.items : k => v.lable... if %s } }
`
	for _, filter := range []string{"false", `v.label != "skip"`} {
		opt := snapshot(t, fmt.Sprintf(source, filter))
		r := check(t, opt)
		if filter == "false" {
			if r.Errors != 0 {
				t.Fatalf("unreachable comprehension body reported errors: %v", r.Diagnostics)
			}
		} else if r.Errors != 1 || r.Diagnostics[0].Certainty != "possible" {
			t.Fatalf("reachable typo must still be a possible error: %v", r.Diagnostics)
		}
	}
}
