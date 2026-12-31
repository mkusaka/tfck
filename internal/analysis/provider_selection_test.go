package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

const selectionStable = `{"resource_schemas":{"sample_item":{"block":{"attributes":{"ready":{"type":"string","optional":true}}}}}}`
const selectionPreview = `{"resource_schemas":{"sample_item":{"block":{"attributes":{"preview":{"type":"bool","optional":true}}}}},
"data_source_schemas":{"sample_item":{"block":{"attributes":{"preview":{"type":"bool","optional":true}}}}},
"ephemeral_resource_schemas":{"sample_item":{"block":{"attributes":{"preview":{"type":"bool","optional":true}}}}}}`

func TestProviderSelection(t *testing.T) {
	const declarations = `terraform {
 required_providers {
  sample = { source = "example/stable" }
  preview = { source = "registry.example/test/preview" }
 }
}
provider "preview" { alias = "selected" }
`
	const previewAddress = "registry.example/test/preview"
	const stableAddress = "registry.terraform.io/example/stable"
	const schema = `{"format_version":"1.0","provider_schemas":{%s}}`
	stable := fmt.Sprintf(`%q:%s`, stableAddress, selectionStable)
	preview := fmt.Sprintf(`%q:%s`, previewAddress, selectionPreview)
	for _, tc := range []struct {
		name, schemas, config, child, code, address, certainty string
	}{
		{name: "default", schemas: stable + "," + preview, config: `resource "sample_item" "test" { ready = "ok" }`},
		{name: "preview alias", schemas: stable + "," + preview, config: `resource "sample_item" "test" {
 provider = preview.selected
 preview = true
}`},
		{name: "default rejects preview field", schemas: stable + "," + preview, config: `resource "sample_item" "test" { preview = true }`, code: "TFCK-V001", address: "sample_item.test", certainty: "definite"},
		{name: "unknown count", schemas: stable + "," + preview, config: `variable "items" { type = list(string) }
resource "sample_item" "test" {
 count = length(var.items)
 preview = true
}`, code: "TFCK-V001", address: "sample_item.test", certainty: "possible"},
		{name: "missing provider", schemas: stable, config: `resource "sample_item" "test" {
 provider = preview.selected
 preview = true
}`, code: "TFCK_SCHEMA", address: "sample_item.test", certainty: "unknown"},
		{name: "child defaults are independent", schemas: stable + "," + preview, config: `module "child" { source = "./child" }`, child: `terraform {
 required_providers { sample = { source = "registry.example/test/preview" } }
}
resource "sample_item" "test" { preview = true }`},
		{name: "remapped alias", schemas: stable + "," + preview, config: `module "child" {
 source = "./child"
 providers = { sample.use = preview.selected }
}`, child: `terraform {
 required_providers {
  sample = { source = "registry.example/test/preview", configuration_aliases = [sample.use] }
 }
}
resource "sample_item" "test" {
 provider = sample.use
 preview = true
}`},
		{name: "legacy child remap", schemas: stable + "," + preview, config: `module "child" {
 source = "./child"
 providers = { sample = preview.selected }
}`, child: `resource "sample_item" "test" { preview = true }`},
		{name: "remap before a feedback output is demanded", schemas: stable + "," + preview, config: `module "child" {
 source = "./child"
 providers = { sample = preview.selected }
 feedback = module.child.independent
}
locals { early = module.child.used }
`, child: `variable "feedback" { type = bool }
resource "sample_item" "test" { preview = true }
output "independent" { value = sample_item.test.preview }
output "used" { value = var.feedback }
`},
		{name: "data and ephemeral categories", schemas: stable + "," + preview, config: `data "sample_item" "test" {
 provider = preview.selected
 preview = true
}
ephemeral "sample_item" "test" {
 provider = preview.selected
 preview = true
}
locals { selected = ephemeral.sample_item.test.preview }
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, declarations+tc.config)
			if tc.child != "" {
				opt.Files["child/main.tf"] = []byte(tc.child)
			}
			path := filepath.Join(opt.Root, "schema.json")
			if err := os.WriteFile(path, []byte(fmt.Sprintf(schema, tc.schemas)), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			opt.Provider, err = provider.Load(path, "")
			if err != nil {
				t.Fatal(err)
			}
			r := check(t, opt)
			if tc.code == "" && len(r.Diagnostics) == 0 {
				return
			}
			if tc.code == "" || len(r.Diagnostics) != 1 {
				t.Fatalf("unexpected findings: %+v", r.Diagnostics)
			}
			d := r.Diagnostics[0]
			if d.Code != tc.code || d.Address != tc.address || d.Certainty != tc.certainty ||
				(tc.code == "TFCK_SCHEMA" && (d.Severity != "deferred" || !strings.Contains(d.Message, previewAddress))) ||
				(tc.code != "TFCK_SCHEMA" && d.Severity != "error") {
				t.Fatalf("unexpected finding: %+v", d)
			}
		})
	}
}

func TestEphemeralExpansionKeepsMark(t *testing.T) {
	for _, meta := range []string{"count = var.pick ? 1 : 0", "for_each = var.items"} {
		opt := snapshot(t, `variable "pick" { type = bool }
variable "items" { type = map(string) }
ephemeral "sample_item" "test" {
 `+meta+`
}
`)
		opt.Query = "ephemeral.sample_item.test"
		r := check(t, opt)
		if r.Errors != 0 || r.Answer == nil || !r.Answer.Sensitive || r.Answer.Type != "redacted" {
			t.Fatalf("%s: answer %+v, findings %+v", meta, r.Answer, r.Diagnostics)
		}
	}
}

func TestJSONProviderSelection(t *testing.T) {
	opt := snapshot(t, "")
	opt.Files["main.tf.json"] = []byte(`{
 "terraform":{"required_providers":{"preview":{"source":"registry.example/test/preview"}}},
 "provider":{"preview":{"alias":"selected"}},
 "module":{"child":{"source":"./child","providers":{"sample":"preview.selected"}}},
 "resource":{"sample_item":{"test":{"provider":"preview.selected","preview":true}}}
}`)
	opt.Files["child/main.tf.json"] = []byte(`{"resource":{"sample_item":{"test":{"preview":true}}}}`)
	path := filepath.Join(opt.Root, "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.example/test/preview":`+selectionPreview+`}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	opt.Provider, err = provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if r := check(t, opt); len(r.Diagnostics) != 0 {
		t.Fatal(r.Diagnostics)
	}
}
