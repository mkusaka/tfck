package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/testutil"
	"golang.org/x/mod/sumdb/dirhash"
)

func TestMain(m *testing.M) {
	if os.Getenv("TFCK_TEST_EDITOR_CHILD") == "1" && os.Getenv("TFCK_CACHE_DIR") != "" {
		// The parent owns the temporary cache for the editor subprocess.
		os.Exit(m.Run())
	}
	os.Exit(testutil.WithSchemaCache(m.Run))
}

func TestSchemaCacheCLI(t *testing.T) {
	binary := os.Getenv("TFCK_TEST_FIXTURE")
	if binary == "" {
		t.Skip("set TFCK_TEST_FIXTURE to exercise verified schema caching")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root, cache := t.TempDir(), t.TempDir()
	t.Setenv("TFCK_CACHE_DIR", cache)
	t.Setenv("TF_DATA_DIR", ".terraform")
	const address = "registry.terraform.io/hashicorp/fixture"
	installed := filepath.Join(root, ".terraform", "providers", filepath.FromSlash(address), "1.2.3", runtime.GOOS+"_"+runtime.GOARCH)
	if err := os.MkdirAll(installed, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(installed, "terraform-provider-fixture_v1.2.3"+filepath.Ext(binary))
	if err := os.Symlink(binary, link); err != nil {
		t.Skip("cannot create provider fixture symlink")
	}
	hash, err := dirhash.HashDir(installed, "", dirhash.Hash1)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(root, ".terraform.lock.hcl")
	writeLock := func(hash string) {
		writeProviderFixture(t, lock, fmt.Sprintf("provider %q {\nversion = \"1.2.3\"\nhashes = [%q]\n}\n", address, hash))
	}
	writeLock(hash)
	main := filepath.Join(root, "main.tf")
	const valid = `resource "fixture_item" "valid" { label = "ok" }`
	const invalid = `resource "fixture_item" "invalid" {}`
	writeProviderFixture(t, main, valid)
	invoke := func(want int, args ...string) (string, string) {
		t.Helper()
		var out, stderr bytes.Buffer
		got := runIn(args, &out, &stderr)
		if got != want || strings.Contains(out.String()+stderr.String(), root) || strings.Contains(out.String()+stderr.String(), cache) {
			t.Fatalf("exit %d, want %d; stdout %q; stderr %q", got, want, out.String(), stderr.String())
		}
		return out.String(), stderr.String()
	}
	static := []string{root, "--offline", "--require-complete", "--format", "json"}
	miss := func() {
		t.Helper()
		out, _ := invoke(3, static...)
		if !strings.Contains(out, "TFCK_SCHEMA") || !strings.Contains(out, "tfck init") {
			t.Fatal("missing cache remediation")
		}
	}
	miss()
	invoke(0, root, "--provider-validation", "rpc", "--provider-bin", address+"="+link)
	if entries, err := filepath.Glob(filepath.Join(cache, "format-*")); err != nil || len(entries) != 0 { // Results are kept elsewhere.
		t.Fatalf("explicit executable wrote to the cache: %v, %v", entries, err)
	}
	miss()
	writeLock("h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	if out, stderr := invoke(2, "schema", root); strings.Contains(out, address) || !strings.Contains(stderr, "does not match") {
		t.Fatal("schema command cached an unverified package")
	}
	writeLock(hash)
	miss()
	blocked := filepath.Join(cache, "blocked")
	writeProviderFixture(t, blocked, "not a directory")
	t.Setenv("TFCK_CACHE_DIR", blocked)
	if out, stderr := invoke(2, "schema", root); out != "" || !strings.Contains(stderr, "cannot write schema cache") {
		t.Fatal("schema command did not report a failed cache write")
	}
	invoke(0, root, "--provider-validation", "rpc")
	t.Setenv("TFCK_CACHE_DIR", cache)
	invoke(0, root, "--provider-validation", "rpc")
	invoke(0, static...)

	// The editor's discovered RPC pass warms a fresh cache, too.
	t.Setenv("TFCK_CACHE_DIR", t.TempDir())
	analyze, stop := editorRPC(analysis.Options{}, "", "", nil)(t.Context(), func(msg string) { t.Error(msg) })
	if ds := analyze(t.Context(), root, map[string][]byte{"main.tf": []byte(valid)}); ds == nil || len(ds) != 0 {
		t.Errorf("valid editor RPC result: %v", ds)
	}
	stop()
	invoke(0, static...)

	t.Setenv("TFCK_CACHE_DIR", cache)
	if err := os.RemoveAll(cache); err != nil {
		t.Fatal(err)
	}
	// Filling the cache must not analyze this invalid resource.
	writeProviderFixture(t, main, invalid)
	out, stderr := invoke(0, "schema", root)
	if !strings.Contains(out, address+" 1.2.3") || stderr != "" {
		t.Fatalf("unexpected cache fill result %q, %q", out, stderr)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	out, _ = invoke(1, static...)
	if !strings.Contains(out, "TFCK-V002") || strings.Contains(out, "TFCK_SCHEMA") || strings.Contains(out, "TFCK-V010") {
		t.Fatal("static run did not use the cached schema alone")
	}
	reg, err := provider.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	opt := analysis.Options{Provider: reg}
	if ds := editorDiagnostics(t.Context(), opt, root, map[string][]byte{"main.tf": []byte(invalid)}); len(ds) != 1 || ds[0].Code != "TFCK-V002" {
		t.Fatalf("editor static pass did not use the cached schema: %v", ds)
	}
	if ds := editorDiagnostics(t.Context(), opt, root, map[string][]byte{"main.tf": []byte(valid)}); ds == nil || len(ds) != 0 {
		t.Fatalf("editor reported findings on valid Terraform: %v", ds)
	}
	snapshot := filepath.Join(root, "schema.json")
	writeProviderFixture(t, snapshot, `{"format_version":"1.0","provider_schemas":{"`+address+`":{"resource_schemas":{"fixture_item":{"block":{}}}}}}`)
	invoke(0, append(static, "--schema", snapshot)...)

	const scoped = `terraform {
 required_providers {
  fixture = { source = "hashicorp/fixture" }
 }
}
resource "fixture_item" "target" { label = "ok" }
provider "fixture" { region = [] }
locals { result = provider::fixture::label("fixture") }
output "invalid" { value = provider::fixture::label([]) }
import {
 to = fixture_item.target
 identity = {}
}
`
	writeProviderFixture(t, main, scoped)
	out, _ = invoke(1, static...)
	for _, want := range []string{"TFCK-V006", "Invalid function argument", "TFCK_IMPORT"} {
		if !strings.Contains(out, want) {
			t.Fatalf("cached schema check missing %q: %s", want, out)
		}
	}
	if strings.Contains(out, "TFCK_SCOPE") || strings.Contains(out, "TFCK_SCHEMA") {
		t.Fatalf("cached schema left a check unavailable: %s", out)
	}
	view, close := reg.WithCachedSchemas(t.Context(), root)
	defer close()
	r, err := analysis.Analyze(t.Context(), analysis.Options{Root: root, Provider: view, Query: "local.result"})
	if err != nil || r.Answer == nil || r.Answer.Type != "string" || r.Answer.Known {
		t.Fatalf("cached provider return type was not inferred: %+v, %v", r.Answer, err)
	}
}
