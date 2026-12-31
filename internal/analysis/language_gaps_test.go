package analysis

import (
	"path/filepath"
	"testing"
)

// Terraform 1.15.0 rejects every row with a code and accepts the others.
func TestLanguageGaps(t *testing.T) {
	for _, tc := range []struct{ name, source, code string }{
		{"dynAttr", `resource "terraform_data" "a" {
  dynamic "input" {
    for_each = [1]
    content {}
  }
}`, "TFCK_BLOCK"},
		{"srcSpace", `module "m" {
  source = "not a source"
}`, "TFCK_META"},
		{"srcAbs", `module "m" {
  source = "hashicorp/consul"
}`, "TFCK_META"},
		{"srcVersionGit", `module "m" {
  source = "git::https://example.com/x.git"
  version = "1.0"
}`, "TFCK_META"},
		{"experimentsStr", `terraform {
  experiments = "x"
}`, "TFCK_META"},
		{"language", `terraform {
  language = TF2099
}`, "TFCK_META"},
		{"reqVer", `terraform {
  required_version = "abc"
}`, "TFCK_META"},
		{"backendUnknown", `terraform {
  backend "nope" {}
}`, "TFCK_META"},
		{"backendVar", `variable "x" { default = "a" }
terraform {
  backend "local" {
    path = var.x
  }
}`, "TFCK_META"},
		{"tryRef", `output "a" {
  value = try(each.value, 1)
}`, "TFCK_REFERENCE"},
		{"tryCount", `output "a" {
  value = try(count.index, 1)
}`, "TFCK_REFERENCE"},
		{"trySelf", `output "a" {
  value = try(self.id, 1)
}`, "TFCK_REFERENCE"},
		{"tryPath", `output "a" {
  value = try(path.nope, 1)
}`, "TFCK_REFERENCE"},
		{"tryTerraform", `output "a" {
  value = try(terraform.nope, 1)
}`, "TFCK_REFERENCE"},
		{"depEach", `resource "terraform_data" "a" {
  depends_on = [each.key]
}`, "TFCK_META"},
		{"each in try with for_each", `resource "terraform_data" "a" {
  for_each = { x = 1 }
  input    = try(each.value.y, each.value)
}`, ""},
		{"self in a postcondition", `resource "terraform_data" "a" {
  lifecycle {
    postcondition {
      condition     = try(self.id, "") != "x"
      error_message = "m"
    }
  }
}`, ""},
		{"workspace in try", `output "a" { value = try(terraform.workspace, path.root) }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			r := check(t, snapshot(t, tc.source+"\n"))
			for _, d := range r.Diagnostics {
				if d.Severity == "error" {
					got = d.Code
				}
			}
			if got != tc.code {
				t.Fatalf("got %q, want %q: %+v", got, tc.code, r.Diagnostics)
			}
		})
	}
}

func TestUnused(t *testing.T) {
	const source = `variable "used" { default = 1 }
variable "unused" {
  default = 1
  validation {
    condition     = var.unused > 0
    error_message = "m"
  }
}
locals {
  a = var.used
  b = 2
}
output "o" { value = local.a }
`
	for level, want := range map[string]int{"": 2, "off": 0, "warn": 2, "error": 2} {
		opt := snapshot(t, source)
		root, err := filepath.EvalSymlinks(opt.Root)
		if err != nil {
			t.Fatal(err)
		}
		opt.Unused = map[string]map[string]string{root: {"var.unused": "a", "local.b": "b", "var.gone": "c"}}
		if level != "" {
			levels, err := parseRules([]byte("rules {\n  TFCK_UNUSED = \"" + level + "\"\n}\n"))
			if err != nil {
				t.Fatal(err)
			}
			opt.Rules = levels
		}
		r := check(t, opt)
		got := 0
		for _, d := range r.Diagnostics {
			if d.Code == "TFCK_UNUSED" {
				got++
			}
		}
		if got != want || (r.Errors > 0) != (level == "error") {
			t.Fatalf("%s: %+v", level, r.Diagnostics)
		}
	}
}
