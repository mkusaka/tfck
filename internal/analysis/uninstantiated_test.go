package analysis

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// Terraform 1.15.0 rejects every row with a code while planning and accepts
// the others, whose errors would need a value it does not have yet.
func TestValidateWithoutInstances(t *testing.T) {
	for _, tc := range []struct{ name, source, code string }{
		{"call on a literal", `resource "terraform_data" "a" {
  count = 0
  input = tonumber("x")
}`, "TFCK_EXPRESSION"},
		{"call on a local", `locals { x = "x" }
resource "terraform_data" "a" {
  count = 0
  input = tonumber(local.x)
}`, "TFCK_EXPRESSION"},
		{"call next to an input", `variable "x" { default = "x" }
resource "terraform_data" "a" {
  count = 0
  input = { a = var.x, b = tonumber("x") }
}`, "TFCK_EXPRESSION"},
		{"index of a constant", `locals { x = [] }
resource "terraform_data" "a" {
  count = 0
  input = local.x[0]
}`, "TFCK_EXPRESSION"},
		{"empty for_each", `resource "terraform_data" "a" {
  for_each = {}
  input    = tonumber("x")
}`, "TFCK_EXPRESSION"},
		{"argument type", `data "terraform_remote_state" "a" {
  count     = 0
  backend   = "local"
  workspace = []
}`, "TFCK-V006"},
		{"condition", `locals { x = "x" }
resource "terraform_data" "a" {
  count = 0
  lifecycle {
    precondition {
      condition     = tonumber(local.x) == 1
      error_message = "m"
    }
  }
}`, "TFCK_EXPRESSION"},
		{"provisioner", `locals { x = ["x"] }
resource "terraform_data" "a" {
  count = 0
  provisioner "local-exec" { command = local.x }
}`, "TFCK_PROVISIONER"},
		{"input", `variable "x" { default = "x" }
resource "terraform_data" "a" {
  count = 0
  input = tonumber(var.x)
}`, ""},
		{"local from an input", `variable "x" { default = "x" }
locals { x = var.x }
resource "terraform_data" "a" {
  count = 0
  input = tonumber(local.x)
}`, ""},
		{"another empty resource", `resource "terraform_data" "b" { count = 0 }
resource "terraform_data" "a" {
  count = 0
  input = terraform_data.b[0].output
}`, ""},
		{"index by count", `locals { x = [] }
resource "terraform_data" "a" {
  count = 0
  input = local.x[count.index]
}`, ""},
		{"attribute of each.value", `resource "terraform_data" "a" {
  for_each = {}
  input    = each.value.x + 1
}`, ""},
		{"false condition", `locals { x = false }
resource "terraform_data" "a" {
  count = 0
  lifecycle {
    precondition {
      condition     = local.x
      error_message = "m"
    }
  }
}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { wantOnlyError(t, tc.source, tc.code) })
	}
}

func TestActionInstances(t *testing.T) {
	for _, tc := range []struct{ name, expansion, action, resource, code string }{
		{"missing key", `for_each = toset(["a"])`, `action.example.x["b"]`, "", "TFCK_REFERENCE"},
		{"no key", `for_each = toset(["a"])`, `action.example.x`, "", "TFCK_REFERENCE"},
		{"no expansion", "", `action.example.x[0]`, "", "TFCK_REFERENCE"},
		{"past the count", `count = 1`, `action.example.x[1]`, "", "TFCK_REFERENCE"},
		{"key of one instance", `for_each = toset(["a"])`, `action.example.x[each.key]`, `for_each = toset(["a", "b"])`, "TFCK_REFERENCE"},
		{"no action instance", `count = 0`, `action.example.x[0]`, "", "TFCK_REFERENCE"},
		{"existing key", `for_each = toset(["a"])`, `action.example.x["a"]`, "", ""},
		{"same keys", `for_each = toset(["a"])`, `action.example.x[each.key]`, `for_each = toset(["a"])`, ""},
		{"same count", `count = 2`, `action.example.x[count.index]`, `count = 2`, ""},
		{"no resource instance", `count = 1`, `action.example.x[3]`, `count = 0`, ""},
		{"unknown keys", `for_each = var.keys`, `action.example.x["b"]`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantOnlyError(t, `action "example" "x" {
  `+tc.expansion+`
}
resource "terraform_data" "a" {
  `+tc.resource+`
  lifecycle {
    action_trigger {
      events  = [after_create]
      actions = [`+tc.action+`]
    }
  }
}`+"\nvariable \"keys\" { type = set(string) }\n", tc.code)
		})
	}
}

func TestValidateNestedBlocksWithoutInstances(t *testing.T) {
	schema := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(schema, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"resource_schemas":{"example_item":{"block":{"block_types":{
		"part":{"nesting_mode":"list","min_items":1,"block":{"attributes":{"name":{"type":"string","required":true}}}}}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, elements, content, code string }{
		{"no elements by default", "var.x", "name = part.value", ""},
		{"missing attribute", "var.x == null ? [] : [true]", "name = part.value.x", ""},
		{"missing attribute of a constant", "[true]", "name = part.value.x", "TFCK_EXPRESSION"},
		{"name", "var.x", "nam = part.value", "TFCK-V001"},
		{"required argument", "var.x", "", "TFCK-V002"},
		{"type", "[true]", "name = []", "TFCK-V006"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, concrete := range []bool{false, true} {
				reg, err := provider.Load(schema, "")
				if err != nil {
					t.Fatal(err)
				}
				opt := snapshot(t, `variable "x" { default = [] }
resource "example_item" "a" {
  count = 0
  dynamic "part" {
    for_each = `+tc.elements+`
    content { `+tc.content+` }
  }
}`)
				opt.Provider, opt.Concrete = reg, concrete
				found := tc.code == ""
				for _, d := range check(t, opt).Diagnostics {
					if d.Severity == "error" && tc.code == "" {
						t.Errorf("concrete=%v: %s %s", concrete, d.Code, d.Message)
					}
					found = found || d.Severity == "error" && d.Code == tc.code
				}
				if !found {
					t.Errorf("concrete=%v: missing %s", concrete, tc.code)
				}
			}
		})
	}
}

// wantOnlyError checks symbolic and concrete runs: an input value must not
// decide what happens to a declaration without instances.
func wantOnlyError(t *testing.T, source, code string) {
	t.Helper()
	for _, concrete := range []bool{false, true} {
		opt := snapshot(t, source+"\n")
		opt.Concrete = concrete
		got := ""
		for _, d := range check(t, opt).Diagnostics {
			if d.Severity == "error" && d.Code != "TFCK_REQUIRED" {
				if got != "" && got != d.Code {
					t.Fatal("several errors", got, d.Code, d.Message)
				}
				got = d.Code
			}
		}
		if got != code {
			t.Errorf("concrete=%v: got %q, want %q", concrete, got, code)
		}
	}
}
