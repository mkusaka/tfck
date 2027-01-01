package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// Terraform 1.15.0 validates declarations without instances with unknown
// inputs of the declared type and with the values of constant locals.
func TestValidateValuesWithoutInstances(t *testing.T) {
	const empty = "\nresource \"terraform_data\" \"a\" {\n count = 0\n input = %s\n}"
	for _, tc := range []struct{ name, source, input, code string }{
		{"path local", "locals { x = path.module }", "tonumber(\"a${local.x}\")", "TFCK_EXPRESSION"},
		{"workspace local", "locals { x = terraform.workspace }", "local.x.name", "TFCK_EXPRESSION"},
		{"chain of locals", "locals {\n x = \"a\"\n y = local.x\n}", "tonumber(local.y)", "TFCK_EXPRESSION"},
		{"attribute that the input type lacks", "variable \"x\" {\n type = object({ a = optional(string) })\n}", "var.x.nope", "TFCK_EXPRESSION"},
		{"optional attribute", "variable \"x\" {\n type = object({ a = optional(string) })\n}", "var.x.a", ""},
		{"cycle of locals", "locals {\n x = local.y\n y = local.x\n}", "local.x", "TFCK_CYCLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantOnlyError(t, tc.source+fmt.Sprintf(empty, tc.input), tc.code)
		})
	}
}

// The validation walk changes no later result.
func TestValidationWalkIsContained(t *testing.T) {
	const rest = `variable "x" { default = "x" }
locals { n = tonumber(var.x) }
resource "terraform_data" "b" {
  count = 2
  input = [local.n, count.index]
}
output "o" { value = terraform_data.b[2] }
`
	const empty = "resource \"terraform_data\" \"a\" {\n count = 0\n input = var.x\n}\n"
	for _, concrete := range []bool{false, true} {
		run := func(src string) Report {
			opt := snapshot(t, src)
			opt.Concrete = concrete
			return check(t, opt)
		}
		a, b := run(rest), run(rest+empty)
		if a.Errors == 0 || a.Errors != b.Errors || len(a.Diagnostics) != len(b.Diagnostics) {
			t.Errorf("concrete=%v: %+v\n%+v", concrete, a.Diagnostics, b.Diagnostics)
		}
	}
}

// An action without instances still has a configuration to validate.
func TestActionWithoutInstances(t *testing.T) {
	schema := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(schema, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"action_schemas":{"example_run":{"block":{"attributes":{"a":{"type":"number","optional":true}}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := provider.Load(schema, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, concrete := range []bool{false, true} {
		opt := snapshot(t, "action \"example_run\" \"x\" {\n count = 0\n config {\n  a = tonumber(\"x\")\n }\n}")
		opt.Provider, opt.Concrete = reg, concrete
		if got := found(t, opt, "TFCK_EXPRESSION"); got != "TFCK_EXPRESSION 4" {
			t.Errorf("concrete=%v: %q %+v", concrete, got, check(t, opt).Diagnostics)
		}
	}
}
