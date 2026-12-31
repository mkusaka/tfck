package analysis

import (
	"slices"
	"testing"
)

// Each source fails in Terraform 1.15.0 for every input, or for the callers
// that the finding names. validate accepts all of them.
func TestFailuresBehindUnknownInputs(t *testing.T) {
	const inputs = `variable "s" { type = string }
variable "o" { type = object({ a = string, b = optional(number), c = optional(number, 1), d = optional(object({ e = optional(string) }), {}) }) }
variable "rules" { type = map(object({ port = optional(number), tags = optional(list(string)) })) }
locals {
  envs = { dev = { size = 1 }, prod = { sze = 2 } }
}
`
	for source, want := range map[string]string{
		`output "x" { value = format("%s-%s", var.s) }`:                                                        "TFCK_EXPRESSION",
		`output "x" { value = format("%s", var.s, var.s) }`:                                                    "TFCK_EXPRESSION",
		`output "x" { value = format("%s%%", var.s) }`:                                                         "",
		`output "x" { value = format("%[1]s-%[1]s", var.s) }`:                                                  "",
		`output "x" { value = try(format("%s-%s", var.s), "") }`:                                               "",
		`output "x" { value = replace(var.s, "/(/", "") }`:                                                     "TFCK_EXPRESSION",
		`output "x" { value = replace(var.s, "(", "") }`:                                                       "",
		`output "x" { value = var.o.b + 1 }`:                                                                   "TFCK_OPTIONAL_USE",
		`output "x" { value = "x${var.o.b}" }`:                                                                 "TFCK_OPTIONAL_USE",
		`output "x" { value = "x${var.o.d.e}" }`:                                                               "TFCK_OPTIONAL_USE",
		`output "x" { value = "${var.o.b}" }`:                                                                  "",
		`output "x" { value = var.o.c + 1 }`:                                                                   "",
		`output "x" { value = var.o.b == null ? 0 : var.o.b + 1 }`:                                             "",
		`output "x" { value = coalesce(var.o.b, 1) + 1 }`:                                                      "",
		`output "x" { value = [for r in var.rules : r.port + 1] }`:                                             "TFCK_OPTIONAL_USE",
		`output "x" { value = [for r in var.rules : [for t in r.tags : t]] }`:                                  "TFCK_OPTIONAL_USE",
		`output "x" { value = [for r in var.rules : r.port + 1 if r.port != null] }`:                           "",
		"resource \"terraform_data\" \"a\" {\n  for_each = var.rules\n  input    = \"p${each.value.port}\"\n}": "TFCK_OPTIONAL_USE",
		"resource \"terraform_data\" \"a\" {\n  for_each = { for k, r in var.rules : k => r if r.port != null }\n  input    = \"p${each.value.port}\"\n}": "",
		`output "x" { value = local.envs[var.s].size }`:                                                                                                                                 "TFCK_KEY_COVERAGE",
		`output "x" { value = try(local.envs[var.s].size, 0) }`:                                                                                                                         "",
		`output "x" { value = lookup(local.envs, var.s, {}).size }`:                                                                                                                     "TFCK_KEY_COVERAGE",
		`output "x" { value = lookup(local.envs, var.s, { size = 0 }).size }`:                                                                                                           "",
		"variable \"q\" {\n  type = string\n  validation {\n    condition     = length(var.q)\n    error_message = \"m\"\n  }\n}":                                                       "TFCK_CONDITION",
		"variable \"q\" {\n  type    = string\n  default = null\n  validation {\n    condition     = length(var.q) > 0\n    error_message = \"m\"\n  }\n}":                              "TFCK_DEFAULT_INVALID",
		"variable \"q\" {\n  type    = string\n  default = null\n  validation {\n    condition     = var.q == null || try(length(var.q) > 0, false)\n    error_message = \"m\"\n  }\n}": "",
	} {
		var got []string
		for _, d := range check(t, snapshot(t, inputs+source)).Diagnostics {
			if d.Severity != "deferred" && !slices.Contains(got, d.Code) && d.Code != "TFCK_COERCE" {
				got = append(got, d.Code)
			}
		}
		if want == "" && len(got) > 0 || want != "" && !slices.Equal(got, []string{want}) {
			t.Errorf("%s: got %v, want %q", source, got, want)
		}
	}
}
