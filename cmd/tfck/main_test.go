package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	root := t.TempDir()
	src := `variable "items" { type=map(object({size=number})) }
 resource "sample" "x" {
 for_each=var.items
 n=each.value.size
 }
 locals { id="private-marker" }
 `
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args   string
		code   int
		expect string
	}{
		{"diagnose --offline --format json", 0, "TFCK_KEYS"},
		{"check --require-complete --format json", 3, "TFCK_KEYS"},
		{"diagnose --mode concrete --format sarif", 1, "TFCK_REQUIRED"},
		{"debug", 0, "sample.x.each.value"},
		{"explain local.id", 0, "dependencies"},
		{"type local.id", 0, "string"},
		{"diagnose --provider-validation rpc", 2, ""},
		{"diagnose --format invalid", 2, ""},
	} {
		var out, stderr bytes.Buffer
		got := run(append(strings.Fields(c.args), "--root", root), &out, &stderr)
		if got != c.code || !strings.Contains(out.String(), c.expect) || got != 2 && !json.Valid(out.Bytes()) {
			t.Fatalf("%v: %d %s %s", c, got, out.String(), stderr.String())
		}
		for _, secret := range []string{root, "private-marker"} {
			if strings.Contains(out.String()+stderr.String(), secret) {
				t.Fatal("unexpected disclosure")
			}
		}
	}
}
func TestCatalog(t *testing.T) {
	var out bytes.Buffer
	if run([]string{"catalog", "../../internal/provider/testdata/aws-manifest.json"}, &out, &out) != 0 || !strings.Contains(out.String(), "provenance") {
		t.Fatal(out.String())
	}
}
