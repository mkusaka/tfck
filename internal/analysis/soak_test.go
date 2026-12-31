package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func TestChildPathsAreRelativeToAnalysisRoot(t *testing.T) {
	opt := snapshot(t, `module "outer" { source = "./outer" }
output "value" { value = module.outer.value }
`)
	opt.Files["outer/main.tf"] = []byte(`module "inner" { source = "./inner" }
output "value" { value = module.inner.value }
`)
	opt.Files["outer/inner/main.tf"] = []byte(`output "value" {
 value = file("${path.module}/message.txt") == file("${path.root}/message.txt")
}
`)
	for _, path := range []string{"message.txt", "outer/inner/message.txt"} {
		full := filepath.Join(opt.Root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	opt.Query = "module.outer.value"
	if r := check(t, opt); r.Errors != 0 || !r.Answer.Known || r.Answer.Type != "bool" {
		t.Fatal(r.Diagnostics, r.Answer)
	}
	opt.Files["outer/inner/main.tf"] = []byte(`output "value" { value = file("${path.module}/missing.txt") }`)
	if r := check(t, opt); r.Errors != 1 {
		t.Fatal(r.Diagnostics)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(opt.Root, "outer/inner/link.txt")); err != nil {
		t.Skip("Symlinks unavailable")
	}
	opt.Files["outer/inner/main.tf"] = []byte(`output "value" { value = file("${path.module}/link.txt") }`)
	if r := check(t, opt); r.Errors != 0 || r.Answer.Known {
		t.Fatal(r.Diagnostics, r.Answer)
	}
}

func TestCheckDataSourceIsLocallyVisible(t *testing.T) {
	const sources = `provider "example" { alias = "alternate" }
data "example_item" "global" {}
check "probe" {
 data "example_item" "scoped" {
  provider = example.alternate
  name = "fixture"
 }
 assert {
  condition = data.example_item.scoped.name == data.example_item.global.name
  error_message = "Names differ."
 }
}
`
	opt := snapshot(t, sources)
	if r := check(t, opt); r.Errors != 0 {
		t.Fatal(r.Diagnostics)
	}
	opt.Files["main.tf"] = []byte(sources + `output "invalid" { value = try(data.example_item.scoped.name, null) }`)
	r := check(t, opt)
	if r.Errors != 1 || r.Diagnostics[len(r.Diagnostics)-1].Code != "TFCK_REFERENCE" {
		t.Fatal(r.Diagnostics)
	}
}

func TestEphemeralResourceDeclaresOpaqueMarkedResult(t *testing.T) {
	const source = `ephemeral "sample_item" "item" {
 count = 1
}
locals { result = ephemeral.sample_item.item[0].preview }
`
	opt := snapshot(t, source)
	path := filepath.Join(opt.Root, "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/sample":`+selectionPreview+`}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	opt.Provider, err = provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	opt.Query = "local.result"
	for _, strict := range []bool{false, true} {
		opt.Strict = strict
		r := check(t, opt)
		if r.Errors != 0 || !r.Answer.Sensitive || r.Answer.Known || r.Deferred != 0 {
			t.Fatal(r.Diagnostics, r.Answer)
		}
	}
	opt.Files["main.tf"] = []byte(strings.Replace(source, "count = 1", "count = 1\n unsupported = true", 1))
	if r := check(t, opt); r.Errors != 1 || r.Diagnostics[0].Code != "TFCK-V001" {
		t.Fatal(r.Diagnostics)
	}
	opt.Files["main.tf"] = []byte(`locals { result = try(ephemeral.sample_item.missing.preview, null) }`)
	if r := check(t, opt); r.Errors != 1 || r.Diagnostics[0].Code != "TFCK_REFERENCE" {
		t.Fatal(r.Diagnostics)
	}
}

func TestIgnoreChangesUsesRelativeAttributePaths(t *testing.T) {
	opt := snapshot(t, `resource "example_item" "item" {
 count = 0
 local = { label = "fixture" }
 lifecycle {
  ignore_changes = [local.label]
  precondition {
   condition = var.missing
   error_message = "Invalid input."
  }
 }
}
`)
	r := check(t, opt)
	if r.Errors != 1 || r.Diagnostics[0].Code != "TFCK_REFERENCE" || r.Diagnostics[0].Range.Line != 7 {
		t.Fatal(r.Diagnostics)
	}
}

func TestResourceProvisionersAreNotProviderBlocks(t *testing.T) {
	opt := snapshot(t, `resource "terraform_data" "item" {
 input = "value"
 connection { host = self.output }
 provisioner "local-exec" { command = self.output }
}
`)
	r := check(t, opt)
	if r.Errors != 0 || r.Deferred != 0 {
		t.Fatal(r.Diagnostics)
	}
	opt.Files["main.tf"] = []byte(`resource "terraform_data" "item" {
 provisioner "local-exec" { command = try(var.missing, "fallback") }
 unsupported { field = true }
}
`)
	r = check(t, opt)
	found := map[string]bool{}
	for _, d := range r.Diagnostics {
		if d.Severity == "error" {
			found[d.Code] = true
		}
	}
	if r.Errors != 2 || !found["TFCK_REFERENCE"] || !found["TFCK-V001"] {
		t.Fatal(r.Diagnostics)
	}
}

func TestNestedComputedAttributeCanBeRead(t *testing.T) {
	opt := snapshot(t, `resource "example_item" "item" {
 details { name = "label" }
}
output "id" {
 value = example_item.item.details[0].id
 sensitive = true
}
`)
	const schema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"resource_schemas":{"example_item":{"block":{"block_types":{"details":{"nesting_mode":"list","block":{"attributes":{"name":{"type":"string","required":true},"id":{"type":"string","computed":true}}}}}}}}}}}`
	path := filepath.Join(opt.Root, "schema.json")
	if err := os.WriteFile(path, []byte(schema), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	opt.Provider, err = provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	opt.Query = "example_item.item.details[0].name"
	if r := check(t, opt); r.Errors != 0 || r.Answer.Type != "string" || !r.Answer.Known {
		t.Fatal(r.Diagnostics, r.Answer)
	}
	opt.Query = "example_item.item.details[0].id"
	if r := check(t, opt); r.Errors != 0 || r.Answer.Type != "string" || r.Answer.Known {
		t.Fatal(r.Diagnostics, r.Answer)
	}
	opt.Files["main.tf"] = []byte(strings.Replace(string(opt.Files["main.tf"]), `name = "label"`, `name = sensitive("label")`, 1))
	if r := check(t, opt); r.Errors != 0 || !r.Answer.Sensitive || r.Answer.Type != "redacted" || r.Answer.Known {
		t.Fatal(r.Diagnostics, r.Answer)
	}
	opt.Files["main.tf"] = []byte(`resource "example_item" "item" {
 details { name = "label" }
}
output "invalid" { value = example_item.item.details[0].missing }
`)
	opt.Query = ""
	if r := check(t, opt); r.Errors != 1 {
		t.Fatal(r.Diagnostics)
	}
	opt.Files["main.tf"] = []byte(`resource "example_item" "item" {
 details {}
}
`)
	if r := check(t, opt); r.Errors != 1 || r.Diagnostics[0].Code != "TFCK-V002" {
		t.Fatal(r.Diagnostics)
	}
}

func TestLegacyCollectionTypeShorthand(t *testing.T) {
	for _, typ := range []string{"list", "map"} {
		opt := snapshot(t, `variable "items" { type = `+typ+` }`)
		opt.Query = "var.items"
		if r := check(t, opt); r.Errors != 0 || r.Answer.Type != typ+"(dynamic)" && r.Answer.Type != typ+"(any)" {
			t.Fatal(r.Diagnostics, r.Answer)
		}
		opt.Files["main.tf"] = []byte(`variable "items" { type = "` + typ + `" }`)
		if r := check(t, opt); r.Errors != 1 {
			t.Fatal(r.Diagnostics)
		}
	}
}

func TestProviderFunctionAvailability(t *testing.T) {
	opt := snapshot(t, `terraform {
 required_providers {
  demo = { source = "example/demo" }
 }
}
variable "label" {
 type = string
 validation {
  condition = can(provider::demo::parse(var.label))
  error_message = "Invalid label."
 }
}
output "parsed" { value = provider::demo::parse(var.label).name }
`)
	r := check(t, opt)
	if r.Errors != 0 || r.Deferred != 3 {
		t.Fatal(r.Diagnostics)
	}
	opt.Files["main.tf"] = []byte(`output "bad" { value = provider::missing::parse("x") }`)
	if r := check(t, opt); r.Errors != 1 {
		t.Fatal(r.Diagnostics)
	}
}
