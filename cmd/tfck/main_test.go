package main

import (
	"bytes"
	"encoding/json"
	"errors"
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
		{"--offline --format json", 0, "TFCK_SCHEMA"},
		{"--require-complete --format json", 3, "TFCK_SCHEMA"},
		{"--mode concrete --format sarif", 1, "TFCK_REQUIRED"},
		{"debug", 0, "sample.x.each.value"},
		{"explain local.id", 0, "dependencies"},
		{"type local.id", 0, "string"},
		{"--provider-validation rpc", 2, ""},
		{"--format invalid", 2, ""},
	} {
		var out, stderr bytes.Buffer
		args := append([]string{root}, strings.Fields(c.args)...)
		if !strings.HasPrefix(c.args, "-") {
			args = append(strings.Fields(c.args), "--root", root)
		}
		got := runIn(args, &out, &stderr)
		if got != c.code || !strings.Contains(out.String(), c.expect) || got != 2 && !json.Valid(out.Bytes()) {
			t.Fatalf("%v: %d %s %s", c, got, out.String(), stderr.String())
		}
		if c.expect == "TFCK_SCHEMA" && strings.Contains(out.String(), "TFCK_KEYS") {
			t.Fatal("input-only keys did not need deferral")
		}
		for _, secret := range []string{root, "private-marker"} {
			if strings.Contains(out.String()+stderr.String(), secret) {
				t.Fatal("unexpected disclosure")
			}
		}
	}
}

type failFirstWrite struct{ bytes.Buffer }

func (w *failFirstWrite) Write(p []byte) (int, error) {
	if w.Len() == 0 {
		w.Buffer.WriteByte(0)
		return 0, errors.New("fixture write failed")
	}
	return w.Buffer.Write(p)
}

func TestTextReportWriteFailure(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.tf"), []byte(`locals { x = try(null, "unused") }`), 0600); err != nil {
		t.Fatal(err)
	}
	var out failFirstWrite
	var stderr bytes.Buffer
	if status := runIn([]string{root}, &out, &stderr); status != 2 {
		t.Fatalf("partial report must exit 2, got %d", status)
	}
}

func TestCatalog(t *testing.T) {
	var out bytes.Buffer
	if runIn([]string{"catalog", "../../internal/provider/testdata/aws-manifest.json"}, &out, &out) != 0 || !strings.Contains(out.String(), "provenance") {
		t.Fatal(out.String())
	}
}

func TestReviewedException(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "fixture.tf"), []byte("locals { n = try(null, 0) }"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	args := []string{root, "--format", "json", "--fail-on", "warn"}
	if runIn(args, &out, &errOut) != 1 {
		t.Fatal(out.String(), errOut.String())
	}
	var raw struct{ Diagnostics []struct{ ID string } }
	if err := json.Unmarshal(out.Bytes(), &raw); err != nil || len(raw.Diagnostics) != 1 {
		t.Fatal(err, out.String())
	}
	path := filepath.Join(root, "waivers.json")
	args = append(args, "--suppress", path)
	for _, reason := range []string{"", "fixture-only-exception"} {
		out.Reset()
		waiver, _ := json.Marshal(map[string]string{raw.Diagnostics[0].ID: reason})
		if err := os.WriteFile(path, waiver, 0600); err != nil {
			t.Fatal(err)
		}
		code := runIn(args, &out, &errOut)
		if reason == "" && code != 2 || reason != "" && (code != 0 || !strings.Contains(out.String(), "suppressed") || strings.Contains(out.String(), reason)) {
			t.Fatal(code, out.String())
		}
	}
}

func TestSubcommandHelp(t *testing.T) {
	for _, cmd := range []string{"init", "catalog", "debug", "lsp"} {
		var out bytes.Buffer
		if runIn([]string{cmd, "--help"}, &out, &out) != 0 || !strings.Contains(out.String(), "--offline") {
			t.Fatal(cmd)
		}
	}
}

func TestConstraintsWithLockfile(t *testing.T) {
	root := t.TempDir()
	var out, stderr bytes.Buffer
	if runIn([]string{"lsp", "unused"}, &out, &stderr) != 2 {
		t.Fatal("ignored positional directory")
	}
	if runIn([]string{"catalog", "../../internal/provider/testdata/aws-manifest.json"}, &out, &stderr) != 0 {
		t.Fatal("catalog")
	}
	path := filepath.Join(root, "catalog.json")
	if err := os.WriteFile(path, out.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"4.67.0", "5.0.0"} {
		out.Reset()
		stderr.Reset()
		if err := os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte(`provider "registry.terraform.io/hashicorp/aws" { version = "`+v+`" }`), 0600); err != nil {
			t.Fatal(err)
		}
		status := runIn([]string{"constraints", "aws_sqs_queue.delay_seconds", "--catalog", path, "--root", root}, &out, &stderr)
		if v == "4.67.0" {
			if status != 0 || !strings.Contains(out.String(), "900") {
				t.Fatal("missing matching rules")
			}
		} else if status != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "lockfile") {
			t.Fatal("stale catalog exposed")
		}
	}
}
