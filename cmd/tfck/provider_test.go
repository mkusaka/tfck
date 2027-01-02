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
	"golang.org/x/mod/sumdb/dirhash"
)

func writeProviderFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestProviderDiscoveryCLI(t *testing.T) {
	const address = "registry.example/test/sample"
	root := t.TempDir()
	t.Setenv("TF_DATA_DIR", "plugin-data")
	writeProviderFixture(t, filepath.Join(root, "main.tf"), `locals { n = 1 }`)
	lock := filepath.Join(root, ".terraform.lock.hcl")
	writeProviderFixture(t, lock, `provider "`+address+`" {
 version = "1.2.3"
 hashes = ["zh:1234"]
}`)
	for _, tc := range []struct {
		name, command string
		args          []string
		code          int
		warning       string
	}{
		{"static", "", nil, 0, ""},
		{"offline", "", []string{"--provider-validation", "rpc", "--offline"}, 2, "--offline"},
		{"explicit opt-in", "", []string{"--provider-bin", lock}, 2, "--provider-validation rpc"},
		{"zip hash only", "", []string{"--provider-validation", "rpc"}, 0, address + ": lockfile has no h1 package hash"},
		{"editor", "lsp", []string{"--provider-validation", "rpc"}, 0, ""},
		{"editor offline", "lsp", []string{"--provider-validation", "rpc", "--offline"}, 2, "--offline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			args := append([]string{root}, tc.args...)
			if tc.command == "lsp" {
				args = append([]string{"lsp", "--root", root}, tc.args...)
				empty, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				stdin := os.Stdin
				os.Stdin = empty
				t.Cleanup(func() { os.Stdin = stdin; empty.Close() })
			}
			got := runIn(args, &out, &stderr)
			if got != tc.code || tc.warning == "" && stderr.Len() != 0 || !strings.Contains(stderr.String(), tc.warning) || strings.Contains(stderr.String(), root) {
				t.Fatalf("exit %d, stderr %q", got, stderr.String())
			}
			if tc.name == "zip hash only" && (!strings.Contains(stderr.String(), "tfck init") || !strings.Contains(stderr.String(), "--provider-bin")) {
				t.Fatal("missing remediation")
			}
		})
	}
}

func TestEditorProviderUnavailable(t *testing.T) {
	const address = "registry.example/test/sample"
	root := t.TempDir()
	lock := filepath.Join(root, ".terraform.lock.hcl")
	writeProviderFixture(t, lock, `provider "`+address+`" {
 version = "1.2.3"
 hashes = ["zh:1234"]
}`)
	var messages []string
	analyze, stop := editorRPC(analysis.Options{}, "", "", nil)(t.Context(), func(msg string) { messages = append(messages, msg) })
	defer stop()
	files := map[string][]byte{"main.tf": []byte(`locals { n = 1 }`)}
	for range 2 {
		if ds := analyze(t.Context(), root, files); len(ds) != 0 {
			t.Fatalf("unavailable provider added diagnostics: %v", ds)
		}
	}
	const missingHash = "Provider " + address + ": lockfile has no h1 package hash; run tfck init --keep-providers or pass --provider-bin"
	if len(messages) != 1 || messages[0] != missingHash {
		t.Fatalf("unexpected provider messages: %q", messages)
	}
	writeProviderFixture(t, lock, fmt.Sprintf("provider %q {}", filepath.ToSlash(root)))
	if ds := analyze(t.Context(), root, files); ds != nil || len(messages) != 2 || messages[1] != "Invalid provider lockfile; run tfck init --keep-providers or pass --provider-bin" {
		t.Fatalf("malformed provider address was not redacted: %q", messages)
	}
}

func TestEditorRPCFixture(t *testing.T) {
	binary := os.Getenv("TFCK_TEST_FIXTURE")
	if binary == "" {
		t.Skip("set TFCK_TEST_FIXTURE for the provider handshake test")
	}
	root := t.TempDir()
	opt := analysis.Options{Cache: new(analysis.SyntaxCache)}
	analyze, stop := editorRPC(opt, "", "", []string{binary})(t.Context(), func(msg string) { t.Error(msg) })
	defer stop()
	files := map[string][]byte{"main.tf": []byte(`resource "fixture_item" "sample" { label = "ok" }`)}
	if ds := editorDiagnostics(t.Context(), opt, root, files); len(ds) != 1 || ds[0].Code != "TFCK_SCHEMA" {
		t.Fatalf("static pass unexpectedly used the provider: %v", ds)
	}
	if ds := analyze(t.Context(), root, files); ds == nil || len(ds) != 0 {
		t.Fatalf("provider pass did not clear the schema deferral for valid Terraform: %v", ds)
	}
	files["main.tf"] = []byte(`variable "n" { type = number }
resource "fixture_item" "sample" {
 count = var.n
 label = sensitive("private-example")
}`)
	found := 0
	for _, d := range analyze(t.Context(), root, files) {
		if strings.Contains(fmt.Sprint(d), "private-example") {
			t.Fatal("marked value reached provider diagnostics")
		}
		if d.Code == "TFCK-V010" {
			found++
			if d.Severity != "error" || d.Certainty != "possible" || d.Line != 4 || d.Actual != "" || d.ProviderMessage != "" {
				t.Fatalf("unexpected provider diagnostic: %v", d)
			}
		}
	}
	if found != 1 {
		t.Fatalf("want one provider finding, got %d", found)
	}
}

func TestBuiltinProviderCLI(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main.tf")
	schema := filepath.Join(root, "schema.json")
	writeProviderFixture(t, main, `resource "terraform_data" "test" {
 input = { a = 1 }
 triggers_replace = ["sample", 1]
}
data "terraform_remote_state" "test" {
 backend = "local"
 config = { path = "not-a-state-file" }
 defaults = { a = 1 }
 workspace = "sample"
}
output "id" { value = terraform_data.test.id }
output "state" { value = data.terraform_remote_state.test.outputs.a }
`)
	writeProviderFixture(t, schema, `{"format_version":"1.0","provider_schemas":{"terraform.io/builtin/terraform":{
 "resource_schemas":{"terraform_data":{"block":{"attributes":{
  "id":{"type":"string","computed":true},"output":{"type":"dynamic","computed":true},"input":{"type":"dynamic","optional":true},"triggers_replace":{"type":"dynamic","optional":true}
 }}}},
 "data_source_schemas":{"terraform_remote_state":{"block":{"attributes":{
  "backend":{"type":"string","required":true},"workspace":{"type":"string","optional":true},"outputs":{"type":"dynamic","computed":true},"config":{"type":"dynamic","optional":true},"defaults":{"type":"dynamic","optional":true}
 }}}}
}}}`)
	args := []string{root, "--offline", "--require-complete"}
	for _, extra := range [][]string{nil, {"--schema", schema}} {
		var out, stderr bytes.Buffer
		if got := runIn(append(args, extra...), &out, &stderr); got != 0 || stderr.Len() != 0 || !strings.Contains(out.String(), "0 errors, 0 deferred") {
			t.Fatalf("exit %d, stdout %q, stderr %q", got, out.String(), stderr.String())
		}
	}
	writeProviderFixture(t, main, `resource "terraform_data" "test" { output = "not configurable" }
data "terraform_remote_state" "test" {}`)
	var out, stderr bytes.Buffer
	if got := runIn(args, &out, &stderr); got != 1 || !strings.Contains(out.String(), "[TFCK-V003]") || !strings.Contains(out.String(), "[TFCK-V002]") || strings.Contains(out.String(), "TFCK_SCHEMA") {
		t.Fatalf("exit %d, stdout %q, stderr %q", got, out.String(), stderr.String())
	}
}

func TestOverlappingProviderCLI(t *testing.T) {
	binary := os.Getenv("TFCK_TEST_FIXTURE")
	if binary == "" {
		t.Skip("set TFCK_TEST_FIXTURE to the local protocol fixture")
	}
	abs, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	link := func(name string) string {
		path := filepath.Join(root, "terraform-provider-"+name+"_v1.0.0"+filepath.Ext(abs))
		if err := os.Symlink(abs, path); err != nil {
			t.Skip("cannot create provider fixture symlink")
		}
		return path
	}
	stable, preview := link("stable"), link("preview")
	const sources = `terraform {
 required_providers {
  fixture = { source = "example/stable" }
  next = { source = "registry.example/test/preview" }
 }
}
provider "next" { alias = "test" }
`
	const config = sources + `resource "fixture_item" "stable" { label = "ok" }
resource "fixture_item" "preview" {
 provider = next.test
 label = "preview"
 preview = true
}
data "fixture_item" "preview" {
 provider = next.test
 label = "preview"
}
ephemeral "fixture_item" "preview" {
 provider = next.test
 label = "preview"
}
module "child" {
 source = "./child"
 providers = { selected.use = next.test }
}
`
	writeProviderFixture(t, filepath.Join(root, "main.tf"), config)
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	writeProviderFixture(t, filepath.Join(child, "main.tf"), `terraform {
 required_providers {
  selected = { source = "registry.example/test/preview", configuration_aliases = [selected.use] }
 }
}
resource "fixture_item" "test" {
 provider = selected.use
 label = "preview"
 preview = true
}
`)
	base := []string{root, "--provider-validation", "rpc", "--require-complete"}
	for _, tc := range []struct {
		name string
		bins []string
		exit int
		want string
	}{
		{"explicit", []string{"example/stable=" + stable, "registry.example/test/preview=" + preview}, 0, "0 errors, 0 deferred"},
		{"inferred", []string{stable, preview}, 0, "0 errors, 0 deferred"},
		{"duplicate address", []string{"example/stable=" + stable, "registry.terraform.io/example/stable=" + preview}, 2, "Provider unavailable"},
		{"duplicate inferred address", []string{"example/stable=" + stable, stable}, 2, "Provider unavailable"},
		{"missing explicit", []string{"example/stable=" + stable}, 3, "Provider schema unavailable for registry.example/test/preview"},
		{"missing inferred", []string{stable}, 3, "Provider schema unavailable for registry.example/test/preview"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string(nil), base...)
			for _, bin := range tc.bins {
				args = append(args, "--provider-bin", bin)
			}
			var out, stderr bytes.Buffer
			got := runIn(args, &out, &stderr)
			if got != tc.exit || !strings.Contains(out.String()+stderr.String(), tc.want) ||
				strings.Contains(out.String(), "TFCK-V001") || strings.Contains(out.String(), "TFCK-V010") {
				t.Fatalf("exit %d, stdout %q, stderr %q", got, out.String(), stderr.String())
			}
		})
	}
	t.Run("witnesses use both providers", func(t *testing.T) {
		main := sources + `variable "delay" {
 type = number
 validation {
  condition = var.delay <= 1200
  error_message = "Invalid delay."
 }
}
variable "other" { type = string }
resource "fixture_probe" "stable" {
 delay = var.delay
 other = var.other
 gate = "strict"
}
resource "fixture_probe" "next" {
 provider = next.test
 delay = var.delay
 other = var.other
 gate = "strict"
}
`
		writeProviderFixture(t, filepath.Join(root, "main.tf"), main)
		var out, stderr bytes.Buffer
		args := append(append([]string(nil), base...), "--provider-bin", stable, "--provider-bin", preview, "--format", "json")
		if got := runIn(args, &out, &stderr); got != 3 || stderr.Len() != 0 || strings.Count(out.String(), `"code":"TFCK_RANGE"`) != 2 {
			t.Fatalf("exit %d, stdout %q, stderr %q", got, out.String(), stderr.String())
		}
	})
	t.Run("editor applies overlay provider selection", func(t *testing.T) {
		analyze, stop := editorRPC(analysis.Options{}, "", "", []string{stable, preview})(t.Context(), func(msg string) { t.Error(msg) })
		defer stop()
		files := map[string][]byte{"main.tf": []byte(config)}
		if ds := analyze(t.Context(), root, files); ds == nil || len(ds) != 0 {
			t.Fatalf("unexpected diagnostics for overlay: %v", ds)
		}
		files["main.tf"] = []byte(strings.Replace(config, "provider = next.test", "provider = fixture", 1))
		if ds := analyze(t.Context(), root, files); len(ds) != 1 || ds[0].Code != "TFCK-V001" {
			t.Fatalf("overlay selected the wrong provider: %v", ds)
		}
		files["main.tf"] = []byte(config + `resource "fixture_item" "redacted" {
 label = ephemeral.fixture_item.preview.label
}
`)
		ds := analyze(t.Context(), root, files)
		// The label is not write-only, so tfck and the provider both reject it.
		if len(ds) != 2 {
			t.Fatalf("got %d diagnostics, want 2", len(ds))
		}
		for _, d := range ds {
			if d.Code != "TFCK-V010" && d.Code != "TFCK_EPHEMERAL" || d.Actual != "" || d.ProviderMessage != "" {
				t.Fatal("ephemeral result did not stay redacted")
			}
		}
	})
	t.Run("ambiguous filename uses resource type", func(t *testing.T) {
		root := t.TempDir() // Without the module of the cases above.
		base := append([]string{root}, base[1:]...)
		writeProviderFixture(t, filepath.Join(root, "main.tf"), `terraform {
 required_providers {
  fixture = { source = "example/stable" }
  other = { source = "registry.example/test/stable" }
 }
}
resource "fixture_item" "first" { label = "ok" }
resource "fixture_item" "second" {
 provider = other
 label = "ok"
}
`)
		var out, stderr bytes.Buffer
		args := append(append([]string(nil), base...), "--provider-bin", stable)
		if got := runIn(args, &out, &stderr); got != 0 || stderr.Len() != 0 || !strings.Contains(out.String(), "0 errors, 0 deferred") {
			t.Fatalf("exit %d, stdout %q, stderr %q", got, out.String(), stderr.String())
		}
	})
	t.Run("same filename type with disjoint schemas", func(t *testing.T) {
		root := t.TempDir()
		base := append([]string{root}, base[1:]...)
		first, second := link("fallback_first"), link("fallback_second")
		const config = `resource "fixture_item" "first" { label = "ok" }
resource "fixture_probe" "second" { gate = "relaxed" }
`
		args := append(append([]string(nil), base...), "--provider-bin", first, "--provider-bin", second)
		for _, tc := range []struct {
			name, declarations string
			exit               int
		}{
			{name: "no source match"},
			{name: "multiple source matches", declarations: `terraform {
 required_providers {
  fixture = { source = "example/fallback" }
  alternate = { source = "registry.example/test/fallback" }
 }
}
`},
			{name: "same resolved source", declarations: `terraform {
 required_providers { fixture = { source = "example/fallback" } }
}
`, exit: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				writeProviderFixture(t, filepath.Join(root, "main.tf"), tc.declarations+config)
				var out, stderr bytes.Buffer
				if got := runIn(args, &out, &stderr); got != tc.exit || tc.exit == 0 && (stderr.Len() != 0 || !strings.Contains(out.String(), "0 errors, 0 deferred")) {
					t.Fatalf("exit %d, stdout %q, stderr %q", got, out.String(), stderr.String())
				}
			})
		}
	})
}

func TestMultipleProviderCLI(t *testing.T) {
	aws, google := os.Getenv("TFCK_AWS_PROVIDER"), os.Getenv("TFCK_GOOGLE_PROVIDER")
	if aws == "" || google == "" {
		t.Skip("set TFCK_AWS_PROVIDER and TFCK_GOOGLE_PROVIDER for live provider tests")
	}
	const missing = "registry.example/test/missing"
	const broken = "registry.example/test/broken"
	root := t.TempDir()
	cache := t.TempDir()
	platform := runtime.GOOS + "_" + runtime.GOARCH
	t.Setenv("TF_DATA_DIR", "plugin-data")
	writeProviderFixture(t, filepath.Join(root, "main.tf"), `resource "aws_sqs_queue" "test" { name = "sample" }
resource "google_compute_network" "test" { name = "sample" }
`)
	var lock strings.Builder
	for _, p := range []struct{ address, version, intentionalFailure, binary string }{
		{"registry.terraform.io/hashicorp/aws", "6.75.0", "", aws},
		{missing, "1.0.0", "missing", ""},
		{broken, "1.0.0", "bad hash", ""},
		{"registry.terraform.io/hashicorp/google", "8.12.0", "", google},
	} {
		hash := "h1:invalid"
		if p.intentionalFailure != "missing" {
			dir := filepath.Join(root, "plugin-data", "providers", filepath.FromSlash(p.address), p.version, platform)
			if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
				t.Fatal(err)
			}
			cached := filepath.Join(cache, filepath.Base(p.address))
			if err := os.Mkdir(cached, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(cached, dir); err != nil {
				t.Skipf("cannot create package symlink: %v", err)
			}
			if p.binary != "" {
				abs, err := filepath.Abs(p.binary)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(abs, filepath.Join(cached, filepath.Base(abs))); err != nil {
					t.Fatal(err)
				}
				hash, err = dirhash.HashDir(cached, "", dirhash.Hash1)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				writeProviderFixture(t, filepath.Join(cached, "terraform-provider-broken"), "invalid plugin contents")
			}
		}
		fmt.Fprintf(&lock, "provider %q {\nversion=%q\nhashes=[%q]\n}\n", p.address, p.version, hash)
	}
	writeProviderFixture(t, filepath.Join(root, ".terraform.lock.hcl"), lock.String())
	var catalog, stderr bytes.Buffer
	if runIn([]string{"catalog", "../../internal/provider/testdata/aws-manifest.json"}, &catalog, &stderr) != 0 {
		t.Fatal(stderr.String())
	}
	catalogPath := filepath.Join(root, "catalog.json")
	writeProviderFixture(t, catalogPath, catalog.String())
	base := []string{root, "--provider-validation", "rpc", "--catalog", catalogPath}
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"repeatable", []string{"--provider-bin", aws, "--provider-bin", google}, 0},
		{"explicit failure", []string{"--provider-bin", aws, "--provider-bin", filepath.Join(root, "absent")}, 2},
		{"locked", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			got := runIn(append(base, tc.args...), &out, &stderr)
			if got != tc.code || strings.Contains(stderr.String(), root) || strings.Contains(stderr.String(), cache) {
				t.Fatalf("exit %d, stdout %q, stderr %q", got, out.String(), stderr.String())
			}
			if tc.code == 0 && (!strings.Contains(out.String(), "TFCK-V011") || strings.Contains(out.String(), "TFCK_SCHEMA")) {
				t.Fatal(out.String())
			}
			switch tc.name {
			case "locked":
				if !strings.Contains(stderr.String(), missing+":") || !strings.Contains(stderr.String(), broken+":") || strings.Count(stderr.String(), "\n") != 2 {
					t.Fatal(stderr.String())
				}
			case "repeatable":
				if stderr.Len() != 0 {
					t.Fatal(stderr.String())
				}
			case "explicit failure":
				if out.Len() != 0 || stderr.String() != "Provider unavailable\n" {
					t.Fatalf("unexpected output %q, stderr %q", out.String(), stderr.String())
				}
			}
		})
	}
}
