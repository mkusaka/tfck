package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiagnosticDetailsFormats(t *testing.T) {
	root := t.TempDir()
	schema := filepath.Join(root, "schema.json")
	catalog := filepath.Join(root, "catalog.json")
	for path, text := range map[string]string{
		schema: `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"resource_schemas":{"example_item":{"block":{"attributes":{
			"label":{"type":"string","optional":true},"key":{"type":"string","optional":true,"sensitive":true},"token":{"type":"string","optional":true,"write_only":true}}}}}}}}`,
		catalog: `{"version":1,"resources":{"example_item":{"label":[{"kind":"enum","values":["allowed"]}],"key":[{"kind":"enum","values":["allowed"]}],"token":[{"kind":"enum","values":["allowed"]}]}}}`,
		filepath.Join(root, "main.tf"): `variable "temp" {
  ephemeral = true
  default = "ephemeral_marker"
}
resource "example_item" "plain" {
  label = "repair_marker"
  key = "schema_marker"
  token = "write_only_marker"
}
resource "example_item" "sensitive" { label = sensitive("sensitive_marker") }
resource "example_item" "temporary" { label = var.temp }
`,
	} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, format := range []string{"text", "json", "sarif", "debug"} {
		t.Run(format, func(t *testing.T) {
			args := []string{"diagnose", root, "--format", format}
			if format == "debug" {
				args = []string{"debug", root}
			}
			args = append(args, "--mode", "concrete", "--schema", schema, "--catalog", catalog)
			var out, stderr bytes.Buffer
			if run(args, &out, &stderr) != 1 || stderr.Len() != 0 {
				t.Fatal(stderr.String())
			}
			if !strings.Contains(out.String(), "repair_marker") || !strings.Contains(out.String(), "expected") {
				t.Fatal(out.String())
			}
			for _, secret := range []string{"ephemeral_marker", "sensitive_marker", "schema_marker", "write_only_marker"} {
				if strings.Contains(out.String(), secret) {
					t.Fatal("private value in output")
				}
			}
		})
	}
}
