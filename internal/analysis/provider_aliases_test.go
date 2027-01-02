package analysis

import "testing"

// Each row was compared with terraform validate 1.15.0.
func TestProviderAliases(t *testing.T) {
	const child = `terraform {
  required_providers {
    sample = {
      source                = "example/sample"
      configuration_aliases = [sample.other]
    }
  }
}
resource "sample_item" "x" { provider = sample.other }
`
	const root = `terraform {
  required_providers { sample = { source = "example/sample" } }
}
provider "sample" { alias = "west" }
`
	for _, tc := range []struct {
		name, source, child string
		line                int
	}{
		{"declared alias", `resource "sample_item" "x" { provider = sample.west }`, "", 0},
		{"default without a block", `resource "sample_item" "x" { provider = sample }`, "", 0},
		{"undeclared alias", `resource "sample_item" "x" { provider = sample.east }`, "", 5},
		{"undeclared alias of data", `data "sample_item" "x" { provider = sample.east }`, "", 5},
		{"undeclared alias passed", "module \"m\" {\n  source = \"./child\"\n  providers = { sample.other = sample.east }\n}", child, 7},
		{"alias passed", "module \"m\" {\n  source = \"./child\"\n  providers = { sample.other = sample.west }\n}", child, 0},
		{"alias not passed", `module "m" { source = "./child" }`, child, 5},
		{"alias that the module configures itself", `module "m" { source = "./child" }`, child + "provider \"sample\" { alias = \"other\" }\n", 0},
		{"a reusable module on its own", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, root+tc.source+"\n")
			if tc.source == "" {
				opt.Files["main.tf"] = []byte(child)
			}
			if tc.child != "" {
				opt.Files["child/main.tf"] = []byte(tc.child)
			}
			r := check(t, opt)
			line := 0
			for _, d := range r.Diagnostics {
				if d.Severity == "error" {
					if d.Code != "TFCK_PROVIDER" || line != 0 {
						t.Fatal(r.Diagnostics)
					}
					line = d.Range.Line
				}
			}
			if line != tc.line {
				t.Fatalf("got line %d, want %d: %+v", line, tc.line, r.Diagnostics)
			}
		})
	}
}
