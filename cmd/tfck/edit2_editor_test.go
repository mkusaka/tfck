package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/provider"
)

func TestEditorCanceledRequestAndUntrustedLock(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"target.hcl": "# lock A"})
	lock := filepath.Join(root, ".terraform.lock.hcl")
	if err := os.Symlink("target.hcl", lock); err != nil {
		t.Fatal(err)
	}
	var started, closed atomic.Int32
	attach := func(context.Context, string) (lsp.Analyzer, func(), []string) {
		started.Add(1)
		return func(context.Context, string, map[string][]byte) []lsp.Diagnostic {
			return []lsp.Diagnostic{}
		}, func() { closed.Add(1) }, nil
	}
	analyze, stop := editorProviderSession(false, attach)(t.Context(), func(string) {})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := analyze(ctx, root, nil); got != nil {
		t.Fatal(got)
	}
	done := make(chan bool, 1)
	go func() { done <- analyze(t.Context(), root, nil) != nil }()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("active analysis did not start")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled request blocked the next request")
	}
	fixFixture(t, root, map[string]string{"target.hcl": "# lock B"})
	analyze(t.Context(), root, nil)
	stop()
	if started.Load() != 1 || closed.Load() != 1 {
		t.Fatal("linked lockfile restarted a provider", started.Load(), closed.Load())
	}
}

func TestEditorUnavailableExplicitProviderDoesNotDisclosePath(t *testing.T) {
	root := t.TempDir()
	var logs []string
	analyze, stop := editorRPC(analysis.Options{}, "", "", []string{filepath.Join(root, "private-provider-path")})(t.Context(), func(msg string) { logs = append(logs, msg) })
	defer stop()
	files := map[string][]byte{"main.tf": []byte("output \"o\" { value = local.absent }\n")}
	for range 2 {
		if got := analyze(t.Context(), root, files); len(got) != 1 || got[0].Code != "TFCK_REFERENCE" {
			t.Fatal(got)
		}
	}
	if !slices.Equal(logs, []string{"Explicit provider unavailable: startup or schema setup failed"}) {
		t.Fatal(logs)
	}
}

func TestEditorLostInputDoesNotUseEnvironmentOrNotifyClosedFiles(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TF_VAR_n", "123")
	files := map[string][]byte{
		"main.tf":     []byte("variable \"n\" { type = number }\noutput \"bad\" { value = local.missing }\n"),
		"closed.tf":   nil,
		"m/main.tf":   []byte("locals {}\n"),
		"case.tfvars": []byte("n = \"bad\"\n"),
	}
	opt := analysis.Options{Concrete: true, IgnoreEnvironment: true, Vars: []string{"missing.tfvars"}}
	got := editorDiagnostics(t.Context(), opt, root, files)
	if !slices.ContainsFunc(got, func(d lsp.Diagnostic) bool { return d.File == "main.tf" && d.Code == "TFCK_REFERENCE" }) ||
		!slices.ContainsFunc(got, func(d lsp.Diagnostic) bool { return d.File == "case.tfvars" && d.Code == "TFCK_TYPE" }) {
		t.Fatal(got)
	}
	for _, d := range got {
		if d.Code == "TFCK_INPUT_UNAVAILABLE" && d.File != "main.tf" || d.Code == "TFCK_REQUIRED" {
			t.Error(d)
		}
	}
	if !slices.ContainsFunc(got, func(d lsp.Diagnostic) bool { return d.Code == "TFCK_INPUT_UNAVAILABLE" }) {
		t.Fatal("lost input was not reported", got)
	}
}

func TestEditorPreviewsAutomaticInputsIndependentlyOfExternalInputs(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "module")
	fixFixture(t, parent, map[string]string{
		"terraform.tfvars":     "n = 1\n",
		"module/z.auto.tfvars": "other = \"wrong\"\n",
	})
	files := map[string][]byte{
		"main.tf":          []byte("variable \"n\" { type = number }\nvariable \"other\" { type = number }\n"),
		"terraform.tfvars": []byte("n = \"wrong\"\n"),
	}
	opt := analysis.Options{Concrete: true, Vars: []string{filepath.Join(parent, "terraform.tfvars")}}
	got := editorDiagnostics(t.Context(), opt, root, files)
	if !slices.ContainsFunc(got, func(d lsp.Diagnostic) bool {
		return d.Code == "TFCK_TYPE" && d.File == "terraform.tfvars" && d.LinkInput
	}) {
		t.Fatalf("automatic input was not checked in its own preview: %+v", got)
	}
	count := 0
	for _, d := range got {
		if d.Code == "TFCK_TYPE" && d.File == "z.auto.tfvars" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("the automatic preview repeated a diagnostic for a closed file: %+v", got)
	}
}

func TestLockedSourceFactsInCompletionAndDiagnostics(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	t.Setenv("TFCK_CACHE_DIR", cache)
	const address = "registry.terraform.io/hashicorp/fixture"
	const source = `resource "fixture_item" "x" { label = "wrong" }`
	const schema = `{"format_version":"1.0","provider_schemas":{"` + address + `":{"resource_schemas":{"fixture_item":{"block":{"attributes":{"label":{"type":"string","optional":true}}}}}}}}`
	// The number is replacementFormat of the provider package.
	const facts = `{"Address":"` + address + `","Version":"1.0.0","Format":17,"Types":{"fixture_item":{"limits":{"label":[{"kind":"enum","values":["supported"]}]}}}}`
	file := fmt.Sprintf("replacements/%x.json", sha256.Sum256([]byte("17 "+address+" 1.0.0")))
	fixFixture(t, cache, map[string]string{file: facts})
	fixFixture(t, root, map[string]string{
		".terraform.lock.hcl": `provider "` + address + `" { version = "1.0.0" }`,
		"main.tf":             `module "m" { source = "./child" }`,
		"child/main.tf":       source,
		"schema.json":         schema,
	})
	schemaPath := filepath.Join(root, "schema.json")
	reg, err := provider.Load(schemaPath, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	files := map[string][]byte{"main.tf": []byte(source)}
	opt := analysis.Options{Provider: reg}
	args := editorArguments(t.Context(), opt)(root, files, "resource", []string{"fixture_item", "x"}, nil)
	if !slices.ContainsFunc(args, func(a lsp.Argument) bool { return a.Name == "label" && slices.Equal(a.Values, []string{"supported"}) }) {
		t.Fatal(args)
	}
	t.Chdir(root)
	var out, stderr strings.Builder
	if exit := run([]string{"child", "--complete", `resource "fixture_item" "x" { label = "s`, "--schema", schemaPath}, &out, &stderr); exit != 0 || !strings.HasPrefix(out.String(), "supported") {
		t.Fatal(exit, &out, &stderr)
	}
	out.Reset()
	stderr.Reset()
	if exit := run([]string{"--schema", schemaPath, "--format", "json"}, &out, &stderr); exit != 1 || !strings.Contains(out.String(), "TFCK-V007") {
		t.Fatal(exit, &out, &stderr)
	}
}
