package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type acceptanceFinding struct {
	code, severity string
	line           int
}

type acceptanceCase struct {
	name, source, child, profile string
	exit                         int
	want                         []acceptanceFinding
	allowDeferred                bool
}

const acceptanceOutput = `output "settings" { value = { name = "probe" } }
`

const acceptanceObject = `variable "settings" { type = object({ enabled = bool }) }
`

func TestAcceptance(t *testing.T) {
	for _, tc := range []acceptanceCase{
		{name: "each.value typo", source: `variable "items" { type = map(object({name = bool})) }
resource "fixture_probe" "this" {
  for_each = { for k, item in var.items : k => item if k != plantimestamp() }
  value    = each.value.nmae
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_KEYS", "deferred", 3}, {"TFCK_EXPRESSION", "error", 4}}},
		{name: "sensitive root output", source: `variable "token" {
  type      = string
  sensitive = true
}
output "token" { value = var.token }
`, exit: 1, want: []acceptanceFinding{{"TFCK_SENSITIVE", "error", 5}}},
		{name: "module without instances", source: `module "child" {
  source = "./child"
  count  = 0
  enabled = "maybe"
}
`, child: "variable \"enabled\" { type = bool }\n", exit: 1, want: []acceptanceFinding{{"TFCK_TYPE", "error", 4}}},
		{name: "lifecycle typo", source: `resource "terraform_data" "a" {
  lifecycle { prevent_destory = true }
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_ARGUMENT", "error", 2}}},
		{name: "moved source still declared", source: `resource "terraform_data" "a" {}
resource "terraform_data" "b" {}
moved {
  from = terraform_data.a
  to   = terraform_data.b
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_MOVED", "error", 4}}},
		{name: "removed resource still declared", source: `resource "terraform_data" "a" {}
removed {
  from = terraform_data.a
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_REMOVED", "error", 3}}},
		{name: "import target not declared", source: `import {
  to = terraform_data.a
  id = "x"
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_IMPORT", "error", 2}}},
		{name: "ignored finding", source: `output "a" { value = var.missing } # tfck:ignore TFCK_REFERENCE example
`},
		{name: "map comprehension typo", source: `variable "items" { type = map(object({name = string})) }
output "names" { value = { for k, v in var.items : k => v.nmae } }
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 2}}},
		{name: "list comprehension typo", source: `variable "items" { type = list(object({name = string})) }
output "names" { value = [for v in var.items : v.nmae] }
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 2}}},
		{name: "partially unknown object typo", source: `variable "name" { type = string }
locals { item = { name = var.name, enabled = true } }
output "name" { value = local.item.nmae }
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 3}}},
		{name: "filtered comprehension typo", source: `variable "items" { type = map(object({name = string, enabled = bool})) }
output "names" { value = [for v in var.items : v.nmae if v.enabled] }
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 2}}},
		{name: "module output typo", child: acceptanceOutput, source: `module "child" { source = "./child" }
output "name" { value = module.child.settings.nmae }
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 2}}},
		{name: "module for_each output typo", child: acceptanceOutput, source: `variable "items" { type = set(string) }
module "child" {
  source   = "./child"
  for_each = toset([for k in var.items : k if k != plantimestamp()])
}
output "name" { value = module.child["probe"].settings.nmae }
`, exit: 1, want: []acceptanceFinding{{"TFCK_KEYS", "deferred", 4}, {"TFCK_EXPRESSION", "error", 6}}},
		{name: "guarded heterogeneous for_each", source: `resource "fixture_probe" "this" {
  for_each = { probe = { enabled = true }, other = { label = "probe" } }
  value    = each.key == "probe" ? each.value.enabled : false
}
`},
		{name: "unguarded heterogeneous for_each", source: `resource "fixture_probe" "this" {
  for_each = { probe = { enabled = true }, other = { label = "probe" } }
  value    = each.value.enabled
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 3}}},
		{name: "tuple index out of range", source: `locals { items = ["probe"] }
output "item" { value = local.items[1] }
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 2}}},
		{name: "reference cycle", source: `locals {
  a = local.b
  b = local.a
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_CYCLE", "error", 2}}},
		{name: "module enum validation failure", child: `variable "tier" {
  type = string
  validation {
    condition     = contains(["small", "large"], var.tier)
    error_message = "Choose a supported tier."
  }
}
`, source: `module "child" {
  source = "./child"
  tier   = "medium"
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_CONDITION", "error", 3}}},
		{name: "missing resource", source: `output "missing" { value = fixture_probe.missing.value }
`, exit: 1, want: []acceptanceFinding{{"TFCK_REFERENCE", "error", 1}}},
		{name: "valid typed comprehension", source: `variable "items" { type = map(object({name = string, enabled = bool})) }
output "names" { value = [for v in var.items : v.name if v.enabled] }
`},
		{name: "each.value typo with plan-known keys", source: `variable "items" { type = map(object({name = bool})) }
resource "fixture_probe" "this" {
  for_each = var.items
  value    = each.value.nmae
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 4}}},
		{name: "module for_each output typo with plan-known keys", child: acceptanceOutput, source: `variable "items" { type = set(string) }
module "child" {
  source   = "./child"
  for_each = var.items
}
output "name" { value = module.child["probe"].settings.nmae }
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 6}}},
	} {
		runAcceptance(t, tc)
	}
}

func TestAcceptanceRepairs(t *testing.T) {
	const duplicate = `locals {
  item = {
    name = "first"
    name = "second"
  }
}
`
	const extra = `module "child" {
  source   = "./child"
  settings = { enabled = true, enabeld = false }
}
`
	for _, tc := range []acceptanceCase{
		{name: "bounded symbolic count", source: `variable "on" { type = bool }
resource "fixture_probe" "this" {
  count = var.on ? 1 : 0
  value = true
}
`},
		{name: "apply-time instance keys", source: `resource "terraform_data" "a" { count = 2 }
resource "terraform_data" "b" {
  for_each = toset(terraform_data.a[*].id)
  input    = each.key
}
`, want: []acceptanceFinding{{"TFCK_APPLY_KEYS", "warning", 3}}, allowDeferred: true},
		{name: "built-in resource schema", source: `resource "terraform_data" "this" { input = "probe" }
`},
		{name: "try hides attribute typo", source: `variable "o" { type = object({name = string}) }
output "name" { value = try(var.o.nmae, null) }
`, want: []acceptanceFinding{{"TFCK_HIDDEN_ATTRIBUTE", "warning", 2}}},
		{name: "lookup hides attribute typo", source: `variable "o" { type = object({name = string}) }
output "name" { value = lookup(var.o, "nmae", "z") }
`, want: []acceptanceFinding{{"TFCK_HIDDEN_ATTRIBUTE", "warning", 2}}},
		{name: "map fallbacks are valid", source: `variable "o" { type = map(string) }
output "try" { value = try(var.o.nmae, null) }
output "lookup" { value = lookup(var.o, "nmae", "z") }
`},
		{name: "duplicate key compatible", source: duplicate, want: []acceptanceFinding{{"TFCK_DUPLICATE_KEY", "warning", 4}}},
		{name: "duplicate key strict", source: duplicate, profile: "strict", exit: 1, want: []acceptanceFinding{{"TFCK_DUPLICATE_KEY", "error", 4}}},
		{name: "extra attribute compatible", source: extra, child: acceptanceObject, want: []acceptanceFinding{{"TFCK_EXTRA", "warning", 3}}},
		{name: "extra attribute strict", source: extra, child: acceptanceObject, profile: "strict", exit: 1, want: []acceptanceFinding{{"TFCK_EXTRA", "error", 3}}},
		{name: "strict count coercion", profile: "strict", source: `resource "fixture_probe" "this" { count = "1" }
`, want: []acceptanceFinding{{"TFCK_COERCE", "warning", 1}}},
		{name: "unknown dynamic content typo", source: `variable "items" { type = map(object({enabled = bool})) }
resource "fixture_probe" "this" {
  dynamic "setting" {
    for_each = var.items
    content {
      value = setting.value.enabeld
    }
  }
}
`, exit: 1, want: []acceptanceFinding{{"TFCK_EXPRESSION", "error", 6}}, allowDeferred: true},
	} {
		runAcceptance(t, tc)
	}
}

func runAcceptance(t *testing.T, tc acceptanceCase) {
	t.Helper()
	t.Run(tc.name, func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(tc.source), 0600); err != nil {
			t.Fatal(err)
		}
		if tc.child != "" {
			dir := filepath.Join(root, "child")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(tc.child), 0600); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{root, "--offline", "--mode", "symbolic", "--format", "json", "--schema", "testdata/acceptance/schema.json"}
		if tc.profile != "" {
			args = append(args, "--profile", tc.profile)
		}
		var out, stderr bytes.Buffer
		exit := runIn(args, &out, &stderr)
		var report struct {
			Diagnostics []struct {
				Code, Severity string
				Range          struct {
					File string
					Line int
				}
			}
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatalf("exit %d: could not decode report: %v (%s)", exit, err, stderr.String())
		}
		var got []acceptanceFinding
		for _, d := range report.Diagnostics {
			if tc.allowDeferred && d.Severity == "deferred" {
				continue
			}
			if d.Range.File != "main.tf" {
				t.Errorf("%s: got file %q, want main.tf", d.Code, d.Range.File)
			}
			got = append(got, acceptanceFinding{d.Code, d.Severity, d.Range.Line})
		}
		if exit != tc.exit || !slices.Equal(got, tc.want) {
			t.Errorf("exit %d, findings %v; want exit %d, findings %v", exit, got, tc.exit, tc.want)
		}
	})
}
