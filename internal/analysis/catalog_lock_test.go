package analysis

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
)

func TestCatalogLock(t *testing.T) {
	root := t.TempDir()
	var catalog bytes.Buffer
	if err := provider.GenerateCatalog(&catalog, "../provider/testdata/aws-manifest.json"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "catalog.json")
	if err := os.WriteFile(path, catalog.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := provider.Load("../provider/testdata/aws-schema.json", path)
	if err != nil {
		t.Fatal(err)
	}
	const match = `provider "registry.terraform.io/hashicorp/aws" { version = "4.67.0" }`
	const drift = `provider "registry.terraform.io/hashicorp/aws" { version = "5.0.0" }`
	if err := os.WriteFile(filepath.Join(root, catalogLockName), []byte(drift), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("preserve independent schema error", func(t *testing.T) {
		report, err := Analyze(t.Context(), Options{Root: root, Provider: r, Files: map[string][]byte{
			"main.tf": []byte(`resource "aws_sqs_queue" "sample" {
  delay_seconds = 999
  arn = "redaction-sentinel"
}`),
		}})
		if err != nil || report.Errors != 1 || report.Deferred != 1 || len(report.Diagnostics) != 2 {
			t.Fatal("catalog drift hid a schema error")
		}
		for _, d := range report.Diagnostics {
			if d.ID == "" || d.Range.File != "main.tf" || d.Address != "aws_sqs_queue.sample" {
				t.Fatal("missing source metadata")
			}
			switch d.Code {
			case "TFCK-V003":
				if d.Severity != "error" || d.Range.Line != 3 || d.Provider != "" || d.ProviderVersion != "" {
					t.Fatal("stale catalog attributed to a schema check")
				}
			case "TFCK-V011":
				if d.ProviderVersion != "4.67.0" || d.Provider != "registry.terraform.io/hashicorp/aws" {
					t.Fatal("missing reviewed catalog identity")
				}
			default:
				t.Fatal("unexpected provider finding")
			}
		}
	})
	t.Run("ignore another provider's catalog", func(t *testing.T) {
		opt := Options{Root: root, Provider: r, Files: map[string][]byte{
			"main.tf": []byte(`terraform {
 required_providers { aws = { source = "example/aws" } }
}
resource "aws_sqs_queue" "sample" { delay_seconds = 999 }`),
		}}
		for _, pin := range []string{match, drift} {
			opt.Files[catalogLockName] = []byte(pin)
			report := check(t, opt)
			if len(report.Diagnostics) != 1 || report.Diagnostics[0].Code != "TFCK_SCHEMA" || report.Errors != 0 {
				t.Fatal(report.Diagnostics)
			}
			if rules, ok := LockedConstraints(opt, "aws_sqs_queue", "delay_seconds"); !ok || len(rules) != 0 {
				t.Fatal("constraint query selected another provider")
			}
		}
	})
	t.Run("default root uses the working directory", func(t *testing.T) {
		t.Chdir(root)
		if _, ok := LockedConstraints(Options{Provider: r}, "aws_sqs_queue", "delay_seconds"); ok {
			t.Fatal("ignored the lockfile in the working directory")
		}
	})
	t.Run("absent versus unreadable", func(t *testing.T) {
		dir := t.TempDir()
		opt := Options{Root: dir, Provider: r}
		if _, ok := LockedConstraints(opt, "aws_sqs_queue", "delay_seconds"); !ok {
			t.Fatal("absence of a lockfile must not invalidate a catalog")
		}
		if err := os.Symlink(filepath.Join(root, catalogLockName), filepath.Join(dir, catalogLockName)); err != nil {
			t.Fatal(err)
		}
		if _, ok := LockedConstraints(opt, "aws_sqs_queue", "delay_seconds"); ok {
			t.Fatal("a symlink is not an authoritative lockfile")
		}
	})
	t.Run("only provider codes carry provenance", func(t *testing.T) {
		s := &session{Options: Options{Provider: r}, seen: map[string]bool{}, ruleSource: "aws_sqs_queue"}
		s.add("TFCK_SCOPE", "deferred", "not checked", hcl.Range{})
		if d := s.report.Diagnostics[0]; d.Provider != "" || d.ProviderVersion != "" {
			t.Fatal("unrelated finding inherited catalog provenance")
		}
	})
	cache := new(SyntaxCache)
	for _, tc := range []struct {
		name    string
		overlay []byte
		stale   bool
	}{
		{"disk", nil, true},
		{"match", []byte(match), false},
		{"removed", nil, false},
		{"different provider", []byte(`provider "registry.terraform.io/example/aws" { version = "5.0.0" }`), false},
		{"malformed", []byte("private-sentinel = ["), true},
		{"duplicate", []byte(match + "\n" + match), true},
		{"noncanonical address", []byte(`provider "hashicorp/aws" { version = "4.67.0" }`), true},
		{"empty address", []byte(`provider "" { version = "4.67.0" }`), true},
		{"numeric version", []byte(`provider "registry.terraform.io/hashicorp/aws" { version = 4 }`), true},
		{"typed null version", []byte(`provider "registry.terraform.io/hashicorp/aws" { version = true ? null : "4.67.0" }`), true},
		{"empty version", []byte(`provider "registry.terraform.io/hashicorp/aws" { version = "" }`), true},
		{"expression version", []byte(`provider "registry.terraform.io/hashicorp/aws" { version = var.private }`), true},
		{"missing version", []byte(`provider "registry.terraform.io/hashicorp/aws" {}`), true},
		{"null version", []byte(`provider "registry.terraform.io/hashicorp/aws" { version = null }`), true},
		{"changed", []byte(drift), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := map[string][]byte{
				"main.tf":                  []byte(`module "child" { source = "./child" }`),
				"child/main.tf":            []byte(`resource "aws_sqs_queue" "example" { delay_seconds = 999 }`),
				"child/" + catalogLockName: []byte(match),
			}
			if tc.name != "disk" {
				files[catalogLockName] = tc.overlay
			}
			opt := Options{Root: root, Files: files, Provider: r, Cache: cache}
			rules, ok := LockedConstraints(opt, "aws_sqs_queue", "delay_seconds")
			if ok == tc.stale || (len(rules) == 1) != ok {
				t.Fatal("constraints query disagrees with provider selection")
			}
			report, err := Analyze(t.Context(), opt)
			if err != nil || len(report.Diagnostics) != 1 {
				t.Fatalf("unexpected catalog diagnostic count: %d", len(report.Diagnostics))
			}
			d := report.Diagnostics[0]
			if tc.stale {
				if d.Code != "TFCK-V011" || d.Severity != "deferred" || report.Errors != 0 || report.Deferred != 1 || d.ProviderVersion != "4.67.0" || d.Provider != "registry.terraform.io/hashicorp/aws" {
					t.Fatal("stale catalog was applied")
				}
			} else if d.Code != "TFCK-V007" || d.ProviderVersion != "4.67.0" || report.Errors != 1 {
				t.Fatal("valid catalog was disabled")
			}
			raw, err := json.Marshal(report)
			if err != nil || bytes.Contains(raw, []byte("private-sentinel")) || bytes.Contains(raw, []byte(root)) {
				t.Fatal("lockfile contents leaked")
			}
		})
	}
}
