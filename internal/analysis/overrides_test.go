package analysis

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNativeOverrides(t *testing.T) {
	opt := snapshot(t, `
variable "enabled" { default = true }
locals { value = var.replaced }
output "result" { value = local.value }
resource "terraform_data" "first" {
 input = var.replaced
 lifecycle {
  ignore_changes = [input]
  prevent_destroy = "invalid"
 }
 dynamic "setting" {
  for_each = [1]
  content { bad = var.replaced }
 }
}
resource "terraform_data" "second" {
 setting { bad = var.replaced }
}
module "child" {
 source = "./child"
 _ { note = var.replaced }
}
`)
	opt.Files["z-base.tf"] = opt.Files["main.tf"]
	delete(opt.Files, "main.tf")
	opt.Files["child/main.tf"] = []byte(`variable "note" {}`)
	opt.Files["a_override.tf"] = []byte(`
locals { value = var.also_replaced }
resource "terraform_data" "first" {
 input = var.also_replaced
 setting { bad = var.also_replaced }
}
`)
	opt.Files["override.tf"] = []byte(`
locals { value = 1 }
variable "enabled" { default = false }
output "result" { description = "Merged" }
module "child" { note = "Merged" }
resource "terraform_data" "first" {
 input = 1
 lifecycle { ignore_changes = [missing] }
 dynamic "setting" {
  for_each = []
  content { bad = 1 }
 }
}
resource "terraform_data" "second" {
 dynamic "setting" {
  for_each = []
  content { bad = 1 }
 }
}
`)
	r := check(t, opt)
	want := map[string]int{"z-base.tf:TFCK_META": 1, "override.tf:TFCK_LIFECYCLE_PATH": 1, "override.tf:TFCK_BLOCK": 2}
	for _, d := range r.Diagnostics {
		if d.Severity == "error" {
			want[d.Range.File+":"+d.Code]--
		}
	}
	for _, count := range want {
		if count != 0 {
			t.Fatalf("wrong override diagnostics: %+v", r.Diagnostics)
		}
	}
}

func TestTerraformSettingsOverrides(t *testing.T) {
	opt := snapshot(t, `
terraform {
 backend "local" {}
 required_providers {
  demo = { source = "example.invalid/test/unused" }
  other = { source = "hashicorp/sample" }
 }
}
resource "sample_db" "first" { provider = demo }
resource "sample_db" "second" { provider = other }
provider "demo" {
 alias = "alt"
 _ { alias = var.replaced }
}
`)
	opt.Provider = compatibilitySchema(t)
	opt.Files["a_override.tf.json"] = []byte(`{"terraform":{"cloud":{},"required_providers":{"demo":{"source":"hashicorp/sample"}}}}`)
	opt.Files["override.tf"] = []byte(`
terraform {
 backend "local" {}
}
provider "demo" {
 alias = "alt"
 _ { alias = "a setting" }
}
`)
	r := check(t, opt)
	if r.Errors != 0 || r.Deferred != 1 || r.Diagnostics[0].Address != "provider.demo.alt" || !strings.Contains(r.Diagnostics[0].Message, "live validation") {
		t.Fatalf("settings or provider configurations were not merged: %+v", r.Diagnostics)
	}
}

func TestOverrideDoesNotHideDuplicateBaseSettings(t *testing.T) {
	opt := snapshot(t, "terraform {\n required_providers {}\n}\nterraform {\n required_providers {}\n}\n")
	opt.Files["override.tf"] = []byte("terraform {\n required_providers {}\n}")
	r := check(t, opt)
	if r.Errors != 1 || r.Diagnostics[0].Code != "TFCK_DUPLICATE" || r.Diagnostics[0].Range.File != "main.tf" {
		t.Fatalf("want duplicate base required_providers: %+v", r.Diagnostics)
	}
}

func TestJSONOverridesAndMissingBase(t *testing.T) {
	opt := snapshot(t, `
variable "message" {
  type    = any
  default = 1
}
locals { value = var.replaced }
output "result" { value = local.value }
resource "terraform_data" "example" { not_a_setting = true }
`)
	opt.Files["override.tf.json"] = []byte(`{
 "variable":{"message":{"description":"Merged"},"absent":{"default":"a"}},
 "locals":{"value":"${var.message}","absent":true},
 "output":{"result":{"description":"Merged"}},
 "resource":{"terraform_data":{"example":{"input":true},"absent":{}}}
}`)
	r := check(t, opt)
	if r.Errors != 3 || r.Deferred != 1 {
		t.Fatalf("want missing base declarations and exactly one JSON deferral: %+v", r.Diagnostics)
	}
	for _, d := range r.Diagnostics {
		if d.Range.File != "override.tf.json" || d.Code != "TFCK_REQUIRED" && d.Code != "TFCK_SCOPE" {
			t.Fatalf("unexpected finding: %+v", d)
		}
	}
}

func TestJSONModuleOverride(t *testing.T) {
	opt := snapshot(t, `module "child" { source = "./child" }`)
	opt.Files["child/main.tf"] = []byte(`variable "setting" { type = string }`)
	opt.Files["override.tf.json"] = []byte(`{"module":{"child":{"setting":"overridden"}}}`)
	r := check(t, opt)
	if r.Errors != 0 || r.Deferred != 0 {
		t.Fatalf("module source or input lost in JSON merge: %+v", r.Diagnostics)
	}
}

func TestOverrideKeepsValueMarks(t *testing.T) {
	opt := snapshot(t, `
variable "config" {
 sensitive = true
 ephemeral = true
 default = "earlier"
}
output "result" { value = var.config }
`)
	opt.Files["override.tf.json"] = []byte(`{"variable":{"config":{"default":{"hidden_override_key":"hidden_override_value"}}}}`)
	opt.Concrete = true
	opt.Trace = true
	r := check(t, opt)
	raw, err := json.Marshal(r)
	if err != nil || strings.Contains(string(raw), "hidden_override_") || r.Errors == 0 {
		t.Fatalf("expected marked diagnostic without a value: errors=%d, marshal=%v", r.Errors, err)
	}
}
