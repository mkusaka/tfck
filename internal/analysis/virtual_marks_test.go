package analysis

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func marksSchema(t *testing.T) *provider.Registry {
	t.Helper()
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/aws":{
  "resource_schemas":{"aws_db_instance":{"block":{"attributes":{"password":{"type":"string","sensitive":true,"optional":true},"arn":{"type":"string","computed":true}}}}},
  "data_source_schemas":{"aws_fixture":{"block":{"attributes":{"password":{"type":"string","sensitive":true,"computed":true},"arn":{"type":"string","computed":true}}}}}
}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestVirtualCollectionMarks(t *testing.T) {
	r := marksSchema(t)
	const root = `variable "dbs" { type = map(string) }
variable "size" { type = number }
variable "enabled" { type = bool }
module "db" {
  source = "./child"
  for_each = var.dbs
  label = each.key
}
module "replicas" {
  source = "./child"
  count = var.size
  label = tostring(count.index)
}
resource "aws_db_instance" "db" {
  for_each = var.dbs
  password = "hidden_fixture"
}
data "aws_fixture" "db" { for_each = var.dbs }
locals { copy = module.db }
`
	for _, tc := range []struct{ name, expr, code, severity string }{
		{"module public", `{ for k, v in module.db : k => v.id }`, "", ""},
		{"module private", `{ for k, v in module.db : k => v.pw }`, "TFCK_SENSITIVE", "error"},
		{"resource public", `{ for k, v in aws_db_instance.db : k => v.arn }`, "", ""},
		{"resource private", `{ for k, v in aws_db_instance.db : k => v.password }`, "TFCK_SENSITIVE", "error"},
		{"data public", `[for v in data.aws_fixture.db : v.arn]`, "", ""},
		{"data private", `[for v in data.aws_fixture.db : v.password]`, "TFCK_SENSITIVE", "error"},
		{"count public", `module.replicas[*].id`, "", ""},
		{"count private", `module.replicas[*].pw`, "TFCK_SENSITIVE", "error"},
		{"values public", `[for v in values(local.copy) : v.id]`, "", ""},
		{"values private", `[for v in values(local.copy) : v.pw]`, "TFCK_SENSITIVE", "error"},
		{"nested module public", `[for v in local.copy : v.nested.id]`, "", ""},
		{"nested module private", `[for v in local.copy : v.nested.pw]`, "TFCK_SENSITIVE", "error"},
		{"conditional filter", `[for v in local.copy : v.id if var.enabled]`, "", ""},
		{"unselected private collection", `false ? local.copy : tomap({})`, "", ""},
		{"sensitive filter", `[for v in local.copy : v.id if v.pw != ""]`, "TFCK_SENSITIVE", "error"},
		{"false filter", `[for v in local.copy : v.pw if false]`, "", ""},
		{"merge public", `[for v in merge({}, local.copy) : v.id]`, "", ""},
		{"merge private", `[for v in merge({}, local.copy) : v.pw]`, "TFCK_SENSITIVE", "error"},
		{"merge uniform public", `[for v in merge(module.db, local.copy) : v.id]`, "", ""},
		{"merge uniform private", `[for v in merge(module.db, local.copy) : v.pw]`, "TFCK_SENSITIVE", "error"},
		{"known merge override", `merge(local.copy, { override = { pw = "plain" } })["override"].pw`, "", ""},
		{"known merge attribute override", `merge(local.copy, { override = { pw = "plain" } }).override.pw`, "", ""},
		{"uncertain merge indexed", `merge({ override = { password = "plain" } }, aws_db_instance.db)["override"].password`, "TFCK_SENSITIVE", "deferred"},
		{"opaque fallback", `try(local.copy["other"].pw, "plain")`, "TFCK_SENSITIVE", "deferred"},
		{"opaque public fallback", `try(local.copy["other"].id, "plain")`, "", ""},
		{"opaque marked fallback", `try(local.copy["other"].id, sensitive("hidden_fixture"))`, "TFCK_SENSITIVE", "deferred"},
		{"wrapped private", `{ value = upper(local.copy["a"].pw) }`, "TFCK_SENSITIVE", "error"},
		{"wrapped public", `{ value = upper(local.copy["a"].id) }`, "", ""},
		{"chained private", `[for obj in [for v in local.copy : {value = v.pw}] : obj.value]`, "TFCK_SENSITIVE", "error"},
		{"remove ephemeral", `[for v in ephemeralasnull(local.copy) : v.short]`, "", ""},
		{"ephemeral projection", `[for v in local.copy : v.short]`, "TFCK_EPHEMERAL", "error"},
		{"static public index", `aws_db_instance.db["a"].arn`, "", ""},
		{"static private index", `aws_db_instance.db["a"].password`, "TFCK_SENSITIVE", "error"},
		{"dynamic private index", `local.copy[var.enabled ? "a" : "b"].pw`, "TFCK_SENSITIVE", "error"},
		{"marked key still fails", `{ for k, v in module.db : v.pw => k }`, "TFCK_SENSITIVE", "error"},
		{"whole payload", `local.copy`, "TFCK_SENSITIVE", "error"},
		{"keys only", `keys(local.copy)`, "", ""},
		{"length only", `length(values(local.copy))`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, root+"output \"result\" { value = "+tc.expr+" }\n")
			opt.Provider, opt.Trace = r, true
			opt.Files["child/main.tf"] = []byte(`variable "label" { type = string }
module "nested" {
  source = "./leaf"
  label = var.label
}
output "id" { value = module.nested.id }
output "pw" {
  value = module.nested.pw
  sensitive = true
}
output "short" {
  value = "hidden_fixture"
  ephemeral = true
}
output "nested" { value = module.nested }
`)
			opt.Files["child/leaf/main.tf"] = []byte(`variable "label" { type = string }
output "id" { value = var.label }
output "pw" {
  value = "hidden_fixture_${var.label}"
  sensitive = true
}
`)
			report := check(t, opt)
			found := tc.code == ""
			for _, d := range report.Diagnostics {
				if d.Code == tc.code && d.Severity == tc.severity {
					found = true
				} else if tc.name == "whole payload" && d.Code == "TFCK_EPHEMERAL" && d.Severity == "error" {
					continue
				} else if d.Severity == "error" || d.Code == "TFCK_SENSITIVE" || d.Code == "TFCK_EPHEMERAL" {
					t.Errorf("unexpected finding: %+v", d)
				}
			}
			if !found {
				t.Errorf("want %s %s: %+v", tc.severity, tc.code, report.Diagnostics)
			}
			for _, n := range report.Nodes {
				if n.Address == "output.result" && (n.Sensitive != (tc.code != "") || n.Sensitive && n.Type != "redacted") {
					t.Errorf("unexpected output redaction: %+v", n)
				}
			}
			if raw, _ := json.Marshal([]any{report, report.Nodes}); strings.Contains(string(raw), "hidden_fixture") {
				t.Fatal("report exposed a marked value")
			}
		})
	}
	opt := snapshot(t, root+`resource "terraform_data" "allowed" {
  for_each = module.db
  input = each.value.id
}
resource "terraform_data" "from_resource" {
  for_each = aws_db_instance.db
  input = each.value.arn
}
resource "terraform_data" "values_only" {
  for_each = {for k, v in module.db : k => v.pw}
}
resource "terraform_data" "rejected" {
  for_each = {for k, v in module.db : v.pw => k}
}
resource "terraform_data" "expired" {
  for_each = module.db
  input = each.value.short
}
resource "terraform_data" "expired_values" {
  for_each = {for k, v in module.db : k => v.short}
}
resource "terraform_data" "public_set" {
  for_each = toset([for v in module.db : v.id])
}
resource "terraform_data" "private_set" {
  for_each = toset([for v in module.db : v.pw])
}
resource "terraform_data" "sensitive_filter" {
  for_each = {for k, v in module.db : k => v.id if v.pw != ""}
}
`)
	opt.Provider = r
	opt.Files["child/main.tf"] = []byte(`variable "label" { type = string }
output "id" { value = var.label }
output "pw" { value = sensitive("hidden_fixture_${var.label}") }
output "short" {
  value = "hidden_fixture"
  ephemeral = true
}
`)
	report := check(t, opt)
	errors := map[string]string{}
	for _, d := range report.Diagnostics {
		if d.Severity == "error" {
			errors[d.Address] = d.Code
		}
	}
	if report.Errors != 4 || errors["terraform_data.rejected"] != "TFCK_KEY" || errors["terraform_data.expired"] != "TFCK_EPHEMERAL" ||
		errors["terraform_data.private_set"] != "TFCK_KEY" || errors["terraform_data.sensitive_filter"] != "TFCK_KEY" {
		t.Fatal(report.Diagnostics)
	}
}
