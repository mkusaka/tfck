package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testedModule = `variable "name" { type = string }
variable "size" {
  type    = number
  default = 1
  validation {
    condition     = var.size < 10
    error_message = "Too large."
  }
}
resource "terraform_data" "a" { input = var.name }
output "name" { value = terraform_data.a.input }
output "id" { value = terraform_data.a.id }
`

// Each row was compared with terraform test 1.15.0. A code means that Terraform
// fails, "warning" that it only warns or needs an input from outside the file.
func TestTestFiles(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"ok", `variables {
 name = "x" 
}
run "a" {
 command = plan
 assert {
 condition = output.name == "x"
 error_message = "m"
}
}
`, ""},
		{"failing", `variables {
 name = "x" 
}
run "a" {
 command = plan
 assert {
 condition = output.name == "y"
 error_message = "m"
}
}
`, "TFCK_TEST"},
		{"undeclaredVarRun", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 nope = 1 
}
}
`, "warning"},
		{"undeclaredVarFile", `variables {
 name = "x"
 nope = 1
}
run "a" {
 command = plan 
}
`, ""},
		{"badType", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 size = "abc" 
}
}
`, "TFCK_TYPE"},
		{"missing", `run "a" {
 command = plan 
}
`, "warning"},
		{"undeclaredOutput", `variables {
 name = "x" 
}
run "a" {
 command = plan
 assert {
 condition = output.nope == "y"
 error_message = "m"
}
}
`, "TFCK_REFERENCE"},
		{"undeclaredResource", `variables {
 name = "x" 
}
run "a" {
 command = plan
 assert {
 condition = terraform_data.b.input == "y"
 error_message = "m"
}
}
`, "TFCK_REFERENCE"},
		{"badAttr", `variables {
 name = "x" 
}
run "a" {
 command = plan
 assert {
 condition = terraform_data.a.inputt == "y"
 error_message = "m"
}
}
`, "TFCK_EXPRESSION"},
		{"localRef", `variables {
 name = "x" 
}
run "a" {
 command = plan
 assert {
 condition = local.zz == "y"
 error_message = "m"
}
}
`, "TFCK_REFERENCE"},
		{"laterRun", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 name = run.b.name 
}
}
run "b" {
 command = plan 
}
`, "TFCK_REFERENCE"},
		{"unknownRun", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 name = run.zz.name 
}
}
`, "TFCK_REFERENCE"},
		{"unknownRunOutput", `variables {
 name = "x" 
}
run "a" {
 command = apply 
}
run "b" {
 command = plan
 variables {
 name = run.a.zz 
}
}
`, "TFCK_REFERENCE"},
		{"dupRun", `variables {
 name = "x" 
}
run "a" {
 command = plan 
}
run "a" {
 command = plan 
}
`, "TFCK_DUPLICATE"},
		{"expect", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 size = 50 
}
 expect_failures = [var.size] 
}
`, ""},
		{"expectUndeclared", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 size = 50 
}
 expect_failures = [var.sizes] 
}
`, "TFCK_REFERENCE"},
		{"expectNotCheckable", `variables {
 name = "x" 
}
run "a" {
 command = plan
 expect_failures = [local.x] 
}
`, "TFCK_TEST"},
		{"overrideUndeclared", `variables {
 name = "x" 
}
override_resource {
 target = terraform_data.zz
 values = { id = "x" } 
}
run "a" {
 command = plan 
}
`, ""},
		{"overrideBadAttr", `variables {
 name = "x" 
}
override_resource {
 target = terraform_data.a
 values = { idd = "x" } 
}
run "a" {
 command = apply 
}
`, ""},
		{"overrideConfigured", `variables {
 name = "x" 
}
override_resource {
 target = terraform_data.a
 values = { input = "z" } 
}
run "a" {
 command = apply
 assert {
 condition = output.name == "x"
 error_message = "m"
}
}
`, ""},
		{"badArg", `variables {
 name = "x" 
}
run "a" {
 comand = plan 
}
`, "TFCK_ARGUMENT"},
		{"badBlock", `variables {
 name = "x" 
}
run "a" {
 command = plan
 asserts {
 condition = true 
}
}
`, "TFCK_BLOCK"},
		{"badCommand", `variables {
 name = "x" 
}
run "a" {
 command = destroy 
}
`, "TFCK_TEST"},
		{"varInVars", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 name = var.name 
}
}
`, ""},
		{"varUndeclRef", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 name = var.zz 
}
}
`, "TFCK_REFERENCE"},
		{"assertExtraVar", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 nope = "q" 
}
 assert {
 condition = var.nope == "q"
 error_message = "m"
}
}
`, "warning"},
		{"msgMissing", `variables {
 name = "x" 
}
run "a" {
 command = plan
 assert {
 condition = true 
}
}
`, "TFCK_META"},
		{"moduleMissing", `variables {
 name = "x" 
}
run "a" {
 command = plan
 module {
 source = "./nodir" 
}
}
`, "TFCK_MODULE"},
		{"mockUnknownType", `variables {
 name = "x" 
}
mock_provider "terraform" {
}
run "a" {
 command = plan 
}
`, ""},
		{"constAssert", `variables {
 name = "x" 
}
run "a" {
 command = plan
 assert {
 condition = true
 error_message = "m"
}
}
`, "TFCK_META"},
		{"pathRef", `variables {
 name = "x" 
}
run "a" {
 command = plan
 assert {
 condition = path.module == "."
 error_message = "m"
}
}
`, ""},
		{"overrideInRun", `variables {
 name = "x" 
}
run "a" {
 command = plan
 override_resource {
 target = terraform_data.zz
 values = { id = "x" }
}
}
`, "warning"},
		{"stringAsBool", `variables {
 name = "x" 
}
run "a" {
 command = plan
 variables {
 name = "true" 
}
 assert {
 condition = output.name
 error_message = "m"
}
}
`, ""},
		{"targeted", `variables {
 name = "x" 
}
run "a" {
 command = plan
 plan_options {
 target = [terraform_data.a]
}
 assert {
 condition = output.name == "y"
 error_message = "m"
}
}
`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, testedModule)
			opt.Cases = true
			if err := os.Mkdir(filepath.Join(opt.Root, "tests"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(opt.Root, "tests", "a.tftest.hcl"), []byte(tc.source), 0o600); err != nil {
				t.Fatal(err)
			}
			got := ""
			r := check(t, opt)
			for _, d := range r.Diagnostics {
				switch {
				case d.Range.File != "tests/a.tftest.hcl":
				case d.Severity == "error":
					got = d.Code
				case got == "":
					got = d.Severity
				}
			}
			if got != tc.want || (r.Errors > 0) != strings.HasPrefix(tc.want, "TFCK") {
				t.Fatalf("got %q, want %q: %+v", got, tc.want, r.Diagnostics)
			}
		})
	}
}

// The inputs of a run also find errors in the module itself.
func TestRunsAreCases(t *testing.T) {
	opt := snapshot(t, "variable \"names\" { type = list(string) }\noutput \"first\" { value = var.names[0] }\n")
	opt.Cases = true
	source := "run \"empty\" {\n  variables {\n    names = []\n  }\n}\n"
	if err := os.WriteFile(filepath.Join(opt.Root, "a.tftest.hcl"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	r := check(t, opt)
	if len(r.Diagnostics) != 1 || !strings.Contains(r.Diagnostics[0].Message, "when run \"empty\" in a.tftest.hcl executes") {
		t.Fatalf("%+v", r.Diagnostics)
	}
}
