package analysis

import (
	"strings"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

func TestEval2CaseFilePrecedence(t *testing.T) {
	opt := withFiles(t, snapshot(t, `variable "key" { type = string }`), map[string]string{
		"terraform.tfvars":        `key = "default-file"`,
		"terraform.tfvars.json":   `{"key":"json"}`,
		"01.auto.tfvars":          `key = "first-auto"`,
		"02.auto.tfvars.json":     `{"key":"last-auto"}`,
		"env/03.auto.tfvars":      `key = "separate"`,
		"env/bad.tfvars":          `key =`,
		"env/inherits.tfvars":     `other = "extra"`,
		"separate/main.tf":        `variable "key" { type = string }`,
		"separate/04.auto.tfvars": `key = "other-module"`,
		"inherit.tftest.hcl":      `run "inherit" { command = plan }`,
	})
	m := &module{session: &session{rootDir: opt.Root, ctx: t.Context(), Options: opt.withShared(), sources: map[string][]byte{}, seen: map[string]bool{}}}
	base := map[string]input{"key": {v: cty.StringVal("declared-default")}}
	cases := m.variableFileAssumptions(base)
	want := map[string]string{
		"using env/03.auto.tfvars":                     "separate",
		"using env/inherits.tfvars":                    "last-auto",
		"Terraform loads its automatic variable files": "last-auto",
	}
	if len(cases) != len(want) {
		t.Fatalf("got %d environments, want %d", len(cases), len(want))
	}
	for _, c := range cases {
		key := c.values["key"]
		if value, ok := want[c.label]; !ok || !key.v.RawEquals(cty.StringVal(value)) || !strings.HasSuffix(key.r.Filename, ".tfvars") && !strings.HasSuffix(key.r.Filename, ".tfvars.json") || !c.supplied {
			t.Errorf("%s has the wrong effective input: %#v at %v", c.label, key.v, key.r)
		}
		if _, ok := c.sources["02.auto.tfvars.json"]; !ok {
			t.Errorf("%s lost automatic-file provenance", c.label)
		}
		delete(want, c.label)
	}
	if !base["key"].v.RawEquals(cty.StringVal("declared-default")) || len(base) != 1 {
		t.Fatal("case loading modified the defaults")
	}
	if len(m.testCases) != 1 || !m.testCases[0].values["key"].v.RawEquals(cty.StringVal("last-auto")) {
		t.Fatal("test run did not inherit the automatic inputs")
	}
}

func TestEval2CaseConditions(t *testing.T) {
	opt := snapshot(t, `variable "enabled" { type = bool }
variable "word" {
  type    = string
  default = true
}
locals { disabled = { "false" = 1 } }
output "enabled" { value = local.disabled[tostring(var.enabled)] }
output "word" { value = local.disabled[var.word] }
`)
	opt.Cases = true
	var got []string
	for _, d := range check(t, opt).Diagnostics {
		if d.Certainty == "possible" && strings.Contains(d.Message, ", when ") {
			got = append(got, d.Message)
		}
	}
	if len(got) != 2 || !strings.Contains(got[0], "when var.enabled is true") || !strings.Contains(got[1], "when every input with a default is omitted") || strings.Contains(strings.Join(got, " "), "var.word is true") {
		t.Fatalf("wrong case attributions: %q", got)
	}
}
