package analysis

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Terraform 1.15.0 rejects every row with a code in init, validate or plan, and
// accepts the others.
func TestObjectReferences(t *testing.T) {
	const prelude = `variable "keys" { type = set(string) }
variable "n" { type = number }
variable "on" { type = bool }
resource "terraform_data" "one" { input = { x = 1 } }
resource "terraform_data" "many" { count = var.n }
resource "terraform_data" "each" { for_each = var.keys }
`
	provisioner := func(when, value string) string {
		return "resource \"terraform_data\" \"p\" {\n  for_each = var.keys\n  provisioner \"local-exec\" {\n    when    = " + when + "\n    command = \"echo ${" + value + "}\"\n  }\n}"
	}
	for source, want := range map[string]string{
		`output "o" { value = terraform_data.one.id }`:                                                         "",
		`output "o" { value = try(terraform_data.one.idd, 1) }`:                                                "TFCK_EXPRESSION",
		`output "o" { value = var.on ? terraform_data.many[0].idd : null }`:                                    "TFCK_EXPRESSION",
		`output "o" { value = terraform_data.one.output.y }`:                                                   "TFCK_EXPRESSION",
		`output "o" { value = terraform_data.one.output.x }`:                                                   "",
		`output "o" { value = terraform_data.each.id }`:                                                        "TFCK_REFERENCE",
		`output "o" { value = try(terraform_data.many.id, 1) }`:                                                "TFCK_REFERENCE",
		`output "o" { value = try(terraform_data.one[0].id, 1) }`:                                              "TFCK_REFERENCE",
		`output "o" { value = terraform_data.many[*].id }`:                                                     "",
		`output "o" { value = terraform_data.one[*].id }`:                                                      "",
		`output "o" { value = [for k in var.keys : terraform_data.each[k].id] }`:                               "",
		`output "o" { value = values(terraform_data.each)[*].id }`:                                             "",
		`output "o" { value = try(1, { a = tcp }) }`:                                                           "TFCK_REFERENCE",
		`output "o" { value = [for tcp in var.keys : try(upper(tcp), "")] }`:                                   "",
		provisioner("destroy", "each.key"):                                                                     "",
		provisioner("destroy", "self.id"):                                                                      "",
		provisioner("destroy", "var.n"):                                                                        "TFCK_PROVISIONER",
		provisioner("\"destroy\"", "each.value"):                                                               "TFCK_PROVISIONER",
		provisioner("create", "var.n"):                                                                         "",
		"resource \"terraform_data\" \"r\" {\n  lifecycle { replace_triggered_by = [terraform_data.gone] }\n}": "TFCK_REFERENCE",
		"resource \"terraform_data\" \"r\" {\n  lifecycle { replace_triggered_by = [terraform_data.one] }\n}":  "",
		"resource \"terraform_data\" \"r\" {\n  input {\n    x = 1\n  }\n}":                                    "TFCK_BLOCK",
		"resource \"terraform_data\" \"r\" {\n  input = 1\n  lifecycle {\n    postcondition {\n      condition     = self.input == 2\n      error_message = \"m\"\n    }\n  }\n}":                    "TFCK_CONDITION",
		"resource \"terraform_data\" \"r\" {\n  input = 1\n  lifecycle {\n    postcondition {\n      condition     = self.inputt == 1\n      error_message = \"m\"\n    }\n  }\n}":                   "TFCK_EXPRESSION",
		"resource \"terraform_data\" \"r\" {\n  input = 1\n  lifecycle {\n    postcondition {\n      condition     = self.input == 1 && self.id != \"\"\n      error_message = \"m\"\n    }\n  }\n}": "",
		"module \"m\" { source = \"./gone\" }":                                                 "TFCK_MODULE",
		"resource \"other_thing\" \"r\" {\n  rule {\n    a = terraform_data.one[0].id\n  }\n}": "TFCK_EXPRESSION",
		"resource \"other_thing\" \"r\" {\n  rule {\n    a = lenght(\"b\")\n  }\n}":            "TFCK_EXPRESSION",
		"resource \"other_thing\" \"r\" {\n  count = 0\n  provisioner \"local-exec\" {\n    when       = destroy\n    on_failure = continue\n    command    = \"true\"\n  }\n}": "",
		"terraform {\n  cloud {\n    organization = \"a\"\n    workspaces { name = \"b\" }\n  }\n}":                                                                             "",
		"terraform {\n  cloud {\n    organisation = \"a\"\n  }\n}":                                                                                                              "TFCK_ARGUMENT",
		"terraform {\n  cloud {\n    workspaces {\n      name = \"b\"\n      tags = [\"c\"]\n    }\n  }\n}":                                                                     "TFCK_META",
		"terraform { required_version = [\"1\"] }":                                                                                                                              "TFCK_META",
	} {
		opt := snapshot(t, prelude+source)
		opt.Cases = true
		var got []string
		for _, d := range check(t, opt).Diagnostics {
			if d.Severity == "error" && !slices.Contains(got, d.Code) {
				got = append(got, d.Code)
			}
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%s: got %v, want %q", source, got, want)
		}
	}
}

// Terraform accepts these until it evaluates the call.
func TestCallsInUnusedBranches(t *testing.T) {
	for value, want := range map[string]string{
		`true ? 1 : uper("a")`:           "Call to unknown function uper",
		`try(uper("a"), 1)`:              "Call to unknown function uper",
		`[for x in [] : split("-")]`:     "Not enough function arguments for split",
		`true ? 1 : upper("a", "b")`:     "Too many function arguments for upper",
		`true ? 1 : max([1]...)`:         "",
		`true ? 1 : core::upper("a")`:    "",
		`true ? 1 : provider::x::y("a")`: "",
		`true ? 1 : format("a", 1, 2)`:   "The number of values does not match the format",
	} {
		opt := snapshot(t, "output \"o\" { value = "+value+" }")
		opt.Cases = true
		got := ""
		for _, d := range check(t, opt).Diagnostics {
			if d.Severity == "warning" && strings.Contains(d.Message, "unction") {
				got += d.Message
			}
		}
		if strings.Contains(want, "unction") && got != want || !strings.Contains(want, "unction") && got != "" {
			t.Errorf("%s: %q", value, got)
		}
	}
}

func TestVariableFileMistakes(t *testing.T) {
	for text, want := range map[string]string{
		"region = \"a\"\n":                       "",
		"regoin = \"a\"\n":                       "TFCK_REFERENCE region",
		"regoin = \"a\"\nregion = \"b\"\n":       "",
		"other_tool_setting = 1\nregion = \"a\"": "",
		"region = upper(\"a\")\n":                "TFCK_EXPRESSION ",
		"region = \"a\"\nregion = \"b\"\n":       "TFCK_EXPRESSION ",
	} {
		opt := snapshot(t, "variable \"region\" { type = string }\n")
		opt.Cases = true
		if err := os.WriteFile(filepath.Join(opt.Root, "prod.tfvars"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, d := range check(t, opt).Diagnostics {
			if d.Range.File == "prod.tfvars" {
				got = d.Code + " " + d.Suggestion
			}
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}
