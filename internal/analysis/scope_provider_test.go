package analysis

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

const rpcScopeSource = `terraform {
 required_providers {
  fixture = { source = "example/fixture" }
 }
}
variable "region" { type = string }
provider "fixture" {
 region = "primary"
}
provider "fixture" {
 alias = "alternate"
 %s
}
module "child" {
 source = "./child"
 providers = { source = fixture.alternate }
}
`

const rpcScopeChild = `terraform {
 required_providers {
  source = { source = "example/fixture" }
 }
}
resource "fixture_item" "example" {
 provider = source
 label = "ok"
}
`

func TestScopeProviderRPC(t *testing.T) {
	bin := os.Getenv("TFCK_SCOPE_PROVIDER")
	if bin == "" {
		t.Skip("TFCK_SCOPE_PROVIDER is not set")
	}
	r, err := provider.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.Attach(t.Context(), "example/fixture="+bin); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, config, code string }{
		{"conflict", "region = \"alternate\"\n left = true\n right = true", "TFCK-V010"},
		{"unknown preserved", "region = var.region\n left = true\n right = true", ""},
		{"redacted conflict", "region = \"alternate\"\n left = true\n right = true\n secret = \"hidden-fixture\"", "TFCK-V010"},
		{"missing required", "left = true", "TFCK-V002"},
		{"empty uses defaults", "", ""},
		{"explicit null", "region = null", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			opt := snapshot(t, strings.Replace(rpcScopeSource, "%s", c.config, 1))
			opt.Files["child/main.tf"] = []byte(rpcScopeChild)
			opt.Provider = r
			opt.Query = `provider::fixture::label("fixture")`
			got := check(t, opt)
			if got.Deferred != 0 || got.Answer == nil || got.Answer.Type != "string" || got.Answer.Known {
				t.Fatal(got.Diagnostics, got.Answer)
			}
			if c.code == "" {
				if got.Errors != 0 {
					t.Fatal(got.Diagnostics)
				}
				return
			}
			if got.Errors != 1 || got.Diagnostics[0].Code != c.code || got.Diagnostics[0].Address != "provider.fixture.alternate" {
				t.Fatal(got.Diagnostics)
			}
			d := got.Diagnostics[0]
			switch c.name {
			case "conflict":
				if d.Range.Line != 14 || d.Range.Column != 10 || !strings.Contains(d.ProviderMessage, "Conflicting fixture flags") || d.Actual != "true" {
					t.Fatal(d)
				}
			case "redacted conflict":
				if d.ProviderMessage != "" || d.Actual != "" {
					t.Fatal("provider configuration details were not redacted")
				}
			}
		})
	}
	t.Run("scoped data RPC", func(t *testing.T) {
		opt := snapshot(t, strings.Replace(rpcScopeSource, "%s", "", 1)+`check "probe" {
 data "fixture_item" "probe" {
  provider = fixture.alternate
  label = "invalid"
 }
 assert {
  condition = data.fixture_item.probe.label != ""
  error_message = "Invalid label."
 }
}`)
		opt.Files["child/main.tf"] = []byte(rpcScopeChild)
		opt.Provider = r
		got := check(t, opt)
		if got.Errors != 1 || len(got.Diagnostics) != 1 || got.Diagnostics[0].Code != "TFCK-V010" || got.Diagnostics[0].Address != "check.probe.data.fixture_item.probe" || got.Diagnostics[0].Actual != `"invalid"` {
			t.Fatal(got.Diagnostics)
		}
	})
}

func TestScopeProviderTerraform(t *testing.T) {
	bin, fixture := os.Getenv("TFCK_TERRAFORM"), os.Getenv("TFCK_SCOPE_PROVIDER")
	if bin == "" || fixture == "" {
		t.Skip("TFCK_TERRAFORM and TFCK_SCOPE_PROVIDER are required")
	}
	root := t.TempDir()
	fixture, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}
	// The unpacked local mirror keeps the oracle offline.
	platform, err := scopeTerraform(t, bin, root, "version", "-json")
	if err != nil {
		t.Fatalf("version: %v: %s", err, platform)
	}
	var version struct{ Platform string }
	if err := json.Unmarshal(platform, &version); err != nil || version.Platform == "" {
		t.Fatalf("version: %v: %s", err, platform)
	}
	mirror := filepath.Join(root, "mirror")
	dir := filepath.Join(mirror, "registry.terraform.io", "example", "fixture", "0.0.1", version.Platform)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fixture, filepath.Join(dir, "terraform-provider-fixture_v0.0.1")); err != nil {
		t.Fatal(err)
	}
	writeScopeFile(t, root, "child/main.tf", rpcScopeChild)
	writeScopeFile(t, root, "main.tf", strings.Replace(rpcScopeSource, "%s", "", 1))
	if out, err := scopeTerraform(t, bin, root, "init", "-backend=false", "-input=false", "-plugin-dir="+mirror); err != nil {
		t.Fatalf("init: %v: %s", err, out)
	}
	for _, c := range []struct{ name, config, fn, tfError string }{
		{"empty config", "", `label("fixture")`, ""},
		{"explicit null", "region = null", `label("fixture")`, ""},
		{"missing required", "left = true", `label("fixture")`, "Missing required argument"},
		{"conflict", "region = \"alternate\"\n left = true\n right = true", `label("fixture")`, "Conflicting fixture flags"},
		{"unknown preserved", "region = var.region\n left = true\n right = true", `label("fixture")`, ""},
		{"function missing", "", `missing("fixture")`, "Unknown provider function"},
		{"function argument type", "", `label([])`, "Invalid function argument"},
		{"function arity", "", `label()`, "Not enough function arguments"},
		{"function caught", "", `label([])`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			call := "provider::fixture::" + c.fn
			if c.name == "function caught" {
				call = "can(" + call + ")"
			}
			writeScopeFile(t, root, "main.tf", strings.Replace(rpcScopeSource, "%s", c.config, 1)+"output \"value\" { value = "+call+" }\n")
			out, err := scopeTerraform(t, bin, root, "validate", "-no-color")
			if (err != nil) != (c.tfError != "") || !strings.Contains(string(out), c.tfError) {
				t.Fatalf("validate: %v\n%s", err, out)
			}
		})
	}
}
