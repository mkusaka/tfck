package analysis

import "testing"

// Each row was checked with validate or plan of Terraform 1.15.0.
func TestAgreesWithTerraform(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"alias that converts to text", "provider \"terraform\" {\n  alias = true\n}", ""},
		{"two lifecycle blocks in removed", "removed {\n  from = terraform_data.a\n  lifecycle { destroy = false }\n  lifecycle { destroy = false }\n}", ""},
		{"null version", "terraform {\n  required_version = null\n}", ""},
		{"number as version", "terraform {\n  required_version = 1\n}", "TFCK_META"},
		{"moved from a variable", "variable \"x\" { type = string }\nmoved {\n  from = var.x\n  to   = terraform_data.b\n}\nresource \"terraform_data\" \"b\" {}", "TFCK_MOVED"},
		{"resource type with a reserved name", "moved {\n  from = resource.var.x\n  to   = terraform_data.b\n}\nresource \"terraform_data\" \"b\" {}", ""},
		{"length with a sensitive element", "output \"x\" {\n  value = length({ a = sensitive(\"x\") }) + length([sensitive(\"x\")])\n}", ""},
		{"length of a sensitive collection", "output \"x\" {\n  value = length(sensitive([1]))\n}", "TFCK_SENSITIVE"},
		{"coalesce of what can be null", "variable \"k\" { type = string }\nresource \"terraform_data\" \"a\" {\n  lifecycle {\n    precondition {\n      condition     = length(coalesce(tolist(var.k == \"a\" ? [\"a\", \"b\"] : null), tolist([\"x\"]))) == 1\n      error_message = \"m\"\n    }\n  }\n}", ""},
		{"coalesce to a set of unknown size", "variable \"k\" { type = string }\nlocals {\n  two = [\"a\", var.k]\n  set = toset([var.k, \"a\"])\n}\nresource \"terraform_data\" \"a\" {\n  lifecycle {\n    precondition {\n      condition     = length(tolist(coalesce(local.two, try(local.set, local.two)))) == 1\n      error_message = \"m\"\n    }\n  }\n}", ""},
		{"trigger of a missing data source", "resource \"terraform_data\" \"b\" {\n  lifecycle {\n    replace_triggered_by = [data.x.y]\n  }\n}", "TFCK_REFERENCE"},
	} {
		got := ""
		for _, d := range check(t, snapshot(t, tc.source+"\n")).Diagnostics {
			if d.Severity == "error" {
				got += d.Code
			}
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
