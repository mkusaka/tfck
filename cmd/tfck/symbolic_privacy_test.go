package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

func TestVirtualCollectionMarksNeverRendered(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{
		"main.tf": `variable "items" { type = map(string) }
module "item" {
  source = "./child"
  for_each = var.items
}
locals {
  private = [for v in module.item : v.secret]
  temporary = [for v in module.item : v.session]
  opaque = try(module.item["missing"].secret, {})
}
output "private" { value = local.private }
output "temporary" { value = local.temporary }
output "opaque" { value = local.opaque }
`,
		"child/main.tf": `output "secret" {
  value = { hidden_sensitive_field = "value" }
  sensitive = true
}
output "session" {
  value = { hidden_ephemeral_field = "value" }
  ephemeral = true
}
`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(raw []byte) {
		t.Helper()
		if bytes.Contains(raw, []byte("hidden_sensitive_field")) || bytes.Contains(raw, []byte("hidden_ephemeral_field")) {
			t.Fatal("a marked shape escaped")
		}
	}
	for _, args := range [][]string{
		{"diagnose", root, "--format", "text"},
		{"diagnose", root, "--format", "json"},
		{"diagnose", root, "--format", "sarif"},
		{"debug", root},
		{"type", "local.private", "--root", root},
		{"explain", "local.opaque", "--root", root},
	} {
		var out, stderr bytes.Buffer
		run(append(args, "--offline"), &out, &stderr)
		if out.Len() == 0 || stderr.Len() != 0 {
			t.Fatalf("%s did not return a report", args[0])
		}
		check(out.Bytes())
		if args[0] != "diagnose" && !bytes.Contains(out.Bytes(), []byte(`"redacted"`)) {
			t.Fatalf("%s did not redact the marked result", args[0])
		}
	}
	diagnostics := editorDiagnostics(t.Context(), analysis.Options{}, root, nil)
	encoded, err := json.Marshal(diagnostics)
	if err != nil || len(diagnostics) == 0 {
		t.Fatal("editor diagnostics did not return a report")
	}
	check(encoded)
}

func TestGeneratedMarkedInputsNeverRendered(t *testing.T) {
	const seed = 4129
	t.Logf("PCG seed=(%d, 0)", seed)
	rng := rand.New(rand.NewPCG(seed, 0))
	root := t.TempDir()
	write := func(name, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const catalog = `{"version":1,"resources":{"terraform_data":{"input":[{"kind":"enum","values":["accepted"]}]}}}`
	write("catalog.json", catalog)
	catalogPath := filepath.Join(root, "catalog.json")
	reg, err := provider.Load("", catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		marker := fmt.Sprintf("fixture-%016x-%016x", rng.Uint64(), rng.Uint64())
		mark := []string{"sensitive", "ephemeral", "sensitive = true\n  ephemeral"}[i%3]
		fallback := marker
		if i%2 == 0 {
			// A missing assignment would pass the catalog check, not exercise redaction.
			fallback = "accepted"
		}
		write("main.tf", fmt.Sprintf(`variable "payload" {
  type = string
  %s = true
  default = %q
}
locals {
  alias = var.payload
  rows = merge({ fixed = local.alias }, { second = var.payload })
}
resource "terraform_data" "argument" {
  for_each = local.rows
  input = each.value
}
resource "terraform_data" "key" {
  for_each = { (local.alias) = true }
}
`, mark, fallback))
		if i%2 == 0 {
			write("terraform.tfvars", fmt.Sprintf("payload = %q\n", marker))
		} else if err := os.Remove(filepath.Join(root, "terraform.tfvars")); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"symbolic", "concrete"} {
			for _, profile := range []string{"compatible", "strict"} {
				for _, format := range []string{"json", "text", "sarif"} {
					var out, stderr bytes.Buffer
					status := run([]string{"diagnose", root, "--catalog", catalogPath, "--offline", "--mode", mode, "--profile", profile, "--format", format}, &out, &stderr)
					if bytes.Contains(out.Bytes(), []byte(marker)) || bytes.Contains(stderr.Bytes(), []byte(marker)) {
						t.Fatalf("case %d (%s/%s/%s): marked value escaped", i, mode, profile, format)
					}
					wantStatus, keyCode, providerCode := 0, "TFCK_KEYS", "TFCK-V008"
					if mode == "concrete" {
						wantStatus, keyCode, providerCode = 1, "TFCK_KEY", "TFCK-V007"
					}
					if i%3 != 0 { // Ephemeral keys and persistent arguments fail even symbolically.
						wantStatus, keyCode = 1, "TFCK_EPHEMERAL"
					}
					if status != wantStatus || !bytes.Contains(out.Bytes(), []byte(keyCode)) || !bytes.Contains(out.Bytes(), []byte(providerCode)) || format != "text" && !json.Valid(out.Bytes()) {
						t.Fatalf("case %d (%s/%s/%s): expected key and provider findings, exit %d", i, mode, profile, format, status)
					}
				}
				for _, command := range []string{"debug", "type", "explain"} {
					args := []string{command, root}
					if command != "debug" {
						args = []string{command, "local.rows", "--root", root}
					}
					var out, stderr bytes.Buffer
					run(append(args, "--catalog", catalogPath, "--offline", "--mode", mode, "--profile", profile), &out, &stderr)
					if !json.Valid(out.Bytes()) || !bytes.Contains(out.Bytes(), []byte(`"redacted"`)) || bytes.Contains(out.Bytes(), []byte(marker)) || bytes.Contains(stderr.Bytes(), []byte(marker)) {
						t.Fatalf("case %d (%s/%s/%s): invalid or unredacted query output", i, mode, profile, command)
					}
				}
				diagnostics := editorDiagnostics(t.Context(), analysis.Options{Provider: reg, Strict: profile == "strict", Concrete: mode == "concrete"}, root, nil)
				encoded, err := json.Marshal(diagnostics)
				if err != nil || len(diagnostics) == 0 || bytes.Contains(encoded, []byte(marker)) {
					t.Fatalf("case %d (%s/%s): invalid or unredacted editor diagnostics", i, mode, profile)
				}
			}
		}
	}
}
