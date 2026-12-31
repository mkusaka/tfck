package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func compatibilitySchema(t *testing.T) *provider.Registry {
	t.Helper()
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/sample":{
  "resource_schemas":{"sample_db":{"block":{"attributes":{"password":{"type":"string","sensitive":true,"optional":true},"arn":{"type":"string","computed":true},"count":{"type":"number","optional":true}}}}},
  "data_source_schemas":{"sample_db":{"block":{"attributes":{"password":{"type":"string","sensitive":true,"computed":true},"arn":{"type":"string","computed":true},"provider":{"type":"string","optional":true}}}}},
  "provider":{"block":{"attributes":{"alias":{"type":"string","optional":true}}}},
  "action_schemas":{"sample_ping":{"block":{"attributes":{"host":{"type":"string","required":true}},"block_types":{"target":{"nesting_mode":"list","block":{"attributes":{"port":{"type":"number","required":true}}}}}}}}
}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReleaseLanguageCompatibility(t *testing.T) {
	r := compatibilitySchema(t)
	for _, tc := range []struct{ name, source, code string }{
		{"action", `action "sample_ping" "run" { config { host = "test" } }`, ""},
		{"action invalid config", `action "sample_ping" "run" { config { wrong = 1 } }`, "TFCK-V001"},
		{"action config reference", `action "sample_ping" "run" { config { host = var.missing } }`, "TFCK_REFERENCE"},
		{"action expansion", "action \"sample_ping\" \"run\" {\n for_each = { target = \"test\" }\n config { host = each.value }\n}", ""},
		{"action JSON", `{"action":{"sample_ping":{"run":{"count":1,"config":{"host":"${tostring(count.index)}","target":[{"port":123}]}}}}}`, ""},
		{"action JSON invalid nested config", `{"action":{"sample_ping":{"run":{"config":{"host":"test","target":[{"port":"bad"}]}}}}}`, "TFCK-V006"},
		{"action meta-arguments are exclusive", "action \"sample_ping\" \"run\" {\n count = 1\n for_each = {}\n}", "TFCK_META"},
		{"action no dependency argument", `action "sample_ping" "run" { depends_on = [] }`, "TFCK_ARGUMENT"},
		{"action trigger", "action \"sample_ping\" \"run\" {\n count = 1\n config { host = \"test\" }\n}\nresource \"terraform_data\" \"test\" {\n lifecycle {\n action_trigger {\n events = [after_create]\n actions = [action.sample_ping.run[0]]\n }\n }\n}", ""},
		{"action trigger missing JSON", `{"resource":{"terraform_data":{"test":{"lifecycle":{"action_trigger":{"events":["after_create"],"actions":["action.sample_ping.missing"]}}}}}}`, "TFCK_REFERENCE"},
		{"JSON import plain string is not a collection", `{"resource":{"terraform_data":{"test":{"count":2}}},"import":{"for_each":"[\"a\", \"b\"]","id":"${each.value}","to":"terraform_data.test[each.key]"}}`, "TFCK_IMPORT"},
		{"JSON import template", `{"resource":{"terraform_data":{"test":{"count":2}}},"import":{"for_each":"${[\"a\", \"b\"]}","id":"${each.value}","to":"terraform_data.test[each.key]"}}`, ""},
		{"resource escape", `resource "sample_db" "test" { _ { count = 42 } }`, ""},
		{"data escape", `data "sample_db" "test" { _ { provider = "value" } }`, ""},
		{"provider escape", `provider "sample" { _ { alias = "not a meta alias" } }`, ""},
		{"provisioner escape", "resource \"terraform_data\" \"test\" {\n provisioner \"local-exec\" {\n _ { command = \"fixture\" }\n }\n}", ""},
		{"invalid escaped argument", `resource "sample_db" "test" { _ { wrong = 1 } }`, "TFCK-V001"},
		{"managed destroy", `resource "terraform_data" "test" { lifecycle { destroy = false } }`, ""},
		{"const provider requirements", `variable "provider_source" {
 const = true
 default = "registry.terraform.io/hashicorp/sample"
}
variable "constraint" {
 const = true
 default = ">= 1.0"
}
terraform {
 required_providers {
  demo = { source = var.provider_source, version = var.constraint }
 }
}
resource "sample_db" "test" {
 provider = demo
}`, ""},
		{"JSON const requirements", `{"variable":{"provider_source":{"const":true,"default":"hashicorp/sample"}},"terraform":{"required_providers":{"sample":{"source":"${var.provider_source}"}}}}`, ""},
		{"functional provider source", "terraform {\n required_providers {\n sample = { source = join(\"/\", [\"hashicorp\", \"sample\"]) }\n }\n}", ""},
		{"experimental state store", `terraform { state_store "sample" { argument = 1 } }`, ""},
		{"invalid implicit provider prefix", `resource "_test" "one" {}`, "TFCK_NAME"},
		{"invalid explicit provider prefix", `data "0sample_test" "one" {}`, "TFCK_NAME"},
		{"invalid type with valid override", `resource "_test" "one" { provider = sample }`, "TFCK-V013"},
		{"namespace resource type is legal", `resource "var" "one" {}`, ""},
		{"reserved resource block type", "resource \"terraform_data\" \"one\" {\n locals {}\n}", "TFCK_BLOCK"},
		{"reserved data block type", "data \"terraform_remote_state\" \"one\" {\n backend = \"local\"\n locals {}\n}", "TFCK_BLOCK"},
		{"provider meta variable", `terraform { provider_meta "sample" { setting = var.input } }`, "TFCK_META"},
		{"provider meta literal", `terraform { provider_meta "sample" { setting = "static" } }`, ""},
		{"removed provisioner", `resource "terraform_data" "test" { provisioner "chef" {} }`, "TFCK_PROVISIONER"},
		{"removed provisioner habitat", `resource "terraform_data" "test" { provisioner "habitat" {} }`, "TFCK_PROVISIONER"},
		{"removed provisioner puppet", `resource "terraform_data" "test" { provisioner "puppet" {} }`, "TFCK_PROVISIONER"},
		{"removed provisioner salt-masterless", `resource "terraform_data" "test" { provisioner "salt-masterless" {} }`, "TFCK_PROVISIONER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, tc.source)
			opt.Provider = r
			if strings.HasPrefix(tc.source, "{") {
				opt.Files["main.tf.json"] = opt.Files["main.tf"]
				delete(opt.Files, "main.tf")
			} else {
				// Nested blocks require their own lines in native HCL.
				opt.Files["main.tf"] = []byte(strings.NewReplacer("{ _ {", "{\n _ {", "{ config {", "{\n config {", "{ lifecycle {", "{\n lifecycle {", "{ state_store", "{\n state_store", "{ provider_meta", "{\n provider_meta", "{ provisioner", "{\n provisioner", "} }", "}\n}").Replace(tc.source))
			}
			report := check(t, opt)
			if tc.code == "" && report.Errors == 0 {
				return
			}
			for _, d := range report.Diagnostics {
				if d.Code == tc.code && d.Severity == "error" {
					return
				}
			}
			t.Fatalf("want error %q: %+v", tc.code, report.Diagnostics)
		})
	}
}
