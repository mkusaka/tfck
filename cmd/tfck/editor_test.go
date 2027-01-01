package main

import (
	"context"
	"github.com/mkusaka/tfck/internal/provider"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
)

func TestInputPreviews(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(root+"/terraform.tfvars", []byte("x=-1"), 0600); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"main.tf": []byte(`variable "x" {
 type=number
 validation {
 condition=var.x>0
 error_message="Must be positive."
 }
}`),
		"prod.tfvars":      []byte("x=-2"),
		"dev.tfvars.json":  []byte(`{"x":"bad"}`),
		"terraform.tfvars": []byte("x=1"),
		"z.auto.tfvars":    []byte("x=-3"),
	}
	opt := analysis.Options{Cache: new(analysis.SyntaxCache)}
	check := func(want map[string]string) {
		t.Helper()
		ds := editorDiagnostics(t.Context(), opt, root, files)
		fresh := opt
		fresh.Cache = nil
		if !reflect.DeepEqual(ds, editorDiagnostics(t.Context(), fresh, root, files)) {
			t.Fatal("stale diagnostics")
		}
		got := map[string]string{}
		for _, d := range ds {
			if d.Severity != "error" {
				continue
			}
			if !d.LinkInput || len(d.Related) != 1 || d.Related[0].File != "main.tf" {
				t.Fatalf("location mismatch %+v", d)
			}
			if got[d.File] != "" {
				t.Fatalf("duplicate %+v", d)
			}
			got[d.File] = d.Code
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %v want %v", got, want)
		}
	}
	check(map[string]string{"prod.tfvars": "TFCK_CONDITION", "dev.tfvars.json": "TFCK_TYPE", "z.auto.tfvars": "TFCK_CONDITION"})
	opt.Concrete = true
	opt.Vars = []string{"prod.tfvars"}
	check(map[string]string{"prod.tfvars": "TFCK_CONDITION", "dev.tfvars.json": "TFCK_TYPE"})
	files["prod.tfvars"] = []byte("x=3")
	files["dev.tfvars.json"] = []byte(`{"x":2}`)
	check(map[string]string{})
	opt.Vars = nil
	files["z.auto.tfvars"] = nil
	check(map[string]string{})
	files["terraform.tfvars"] = []byte{}
	ds := editorDiagnostics(t.Context(), opt, root, files)
	for _, d := range ds {
		if d.Code == "TFCK_REQUIRED" {
			return
		}
	}
	t.Fatal("empty buffer fell through to disk")
}

func TestLostInputRetainsSymbolicDiagnostics(t *testing.T) {
	root := t.TempDir()
	opt := analysis.Options{Concrete: true, Vars: []string{"missing.tfvars"}}
	files := map[string][]byte{"main.tf": []byte(`output "bad" {value=var.absent}`)}
	found := map[string]bool{}
	for _, d := range editorDiagnostics(t.Context(), opt, root, files) {
		found[d.Code] = true
	}
	if !found["TFCK_INPUT_UNAVAILABLE"] || !found["TFCK_REFERENCE"] {
		t.Fatal(found)
	}
	files["missing.tfvars"] = []byte{}
	for _, d := range editorDiagnostics(t.Context(), opt, root, files) {
		if d.Code == "TFCK_INPUT_UNAVAILABLE" {
			t.Fatal("stale input notice")
		}
	}
}

func TestEditorProviderLockChange(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	lock := filepath.Join(root, ".terraform.lock.hcl")
	writeProviderFixture(t, lock, "# first pin")
	attached, closed := make(chan string, 8), make(chan string, 8)
	entered, release := make(chan struct{}), make(chan struct{})
	attach := func(_ context.Context, root string) (lsp.Analyzer, func(), []string) {
		data, _ := os.ReadFile(filepath.Join(root, ".terraform.lock.hcl"))
		pin := string(data)
		attached <- pin
		return func(ctx context.Context, _ string, files map[string][]byte) []lsp.Diagnostic {
			if string(files["main.tf"]) == "in flight" {
				close(entered)
				select {
				case <-release:
				case <-t.Context().Done():
				}
			}
			return []lsp.Diagnostic{{Message: pin}}
		}, func() { closed <- pin }, nil
	}
	analyze, stop := editorProviderSession(false, attach)(t.Context(), func(string) {})
	check := func(root, pin string) {
		t.Helper()
		if ds := analyze(t.Context(), root, nil); len(ds) != 1 || ds[0].Message != pin {
			t.Fatalf("unexpected registry: %v", ds)
		}
	}
	check(root, "# first pin")
	check(root, "# first pin")
	check(other, "")
	done := make(chan struct{})
	go func() {
		defer close(done)
		analyze(t.Context(), root, map[string][]byte{"main.tf": []byte("in flight")})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("provider analysis did not start")
	}
	writeProviderFixture(t, lock, "# other pin")
	check(root, "# other pin")
	select {
	case <-closed:
		t.Fatal("registry closed during in-flight validation")
	default:
	}
	close(release)
	<-done
	select {
	case pin := <-closed:
		if pin != "# first pin" {
			t.Fatal("wrong registry was retired")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("old registry was not retired")
	}
	stop()
	if len(attached) != 3 || len(closed) != 2 {
		t.Fatalf("attach count %d; remaining closes %d", len(attached), len(closed))
	}
}

func TestEditorExplicitProvidersStartOnceAndCancelStartup(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	calls, closed := make(chan struct{}, 4), make(chan struct{}, 4)
	ready := make(chan struct{})
	attach := func(ctx context.Context, root string) (lsp.Analyzer, func(), []string) {
		if root != "" {
			t.Error("explicit providers must not be rooted in a module")
		}
		calls <- struct{}{}
		select {
		case <-ready:
		case <-ctx.Done():
		}
		return func(context.Context, string, map[string][]byte) []lsp.Diagnostic { return []lsp.Diagnostic{} }, func() { closed <- struct{}{} }, nil
	}
	start := editorProviderSession(true, attach)
	await := func() {
		t.Helper()
		select {
		case <-calls:
		case <-time.After(5 * time.Second):
			t.Fatal("explicit startup waited for a document")
		}
	}
	analyze, stop := start(t.Context(), func(string) {})
	await()
	stop() // Must cancel startup even if no document was analyzed.
	analyze, stop = start(t.Context(), func(string) {})
	await()
	close(ready)
	for _, dir := range []string{root, other, root} {
		writeProviderFixture(t, filepath.Join(dir, ".terraform.lock.hcl"), "# changed pin")
		if ds := analyze(t.Context(), dir, nil); ds == nil {
			t.Fatal("provider pass did not run")
		}
	}
	stop()
	if len(calls) != 0 || len(closed) != 2 {
		t.Fatalf("unexpected startup or cleanup count: %d, %d", len(calls), len(closed))
	}
}

func TestEditorNotices(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{".tfck.hcl": "rules {"})
	files := map[string][]byte{
		"main.tf": []byte("locals {}\n"), "other.tf": []byte(""), "gone.tf": nil,
		"v.tfvars": []byte(""), "sub/x.tf": []byte(""),
	}
	var got []string
	for _, d := range editorCaseFindings(t.Context(), t, root, files) {
		if d.Code == "TFCK_CONFIG" {
			got = append(got, d.File)
		}
	}
	// One notice for each open file of the module's own configuration.
	if !slices.Equal(got, []string{"main.tf", "other.tf"}) {
		t.Fatal(got)
	}
}

func editorCaseFindings(ctx context.Context, t *testing.T, root string, files map[string][]byte) []lsp.Diagnostic {
	t.Helper()
	reg, err := provider.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reg.Close)
	analyze, stop := editorCases(analysis.Options{Provider: reg})(ctx, func(string) {})
	defer stop()
	return analyze(ctx, root, files)
}

// A preview of an unselected variable file reports on that file only.
func TestEditorPreviewsOnlyTheirInput(t *testing.T) {
	root := t.TempDir()
	files := map[string][]byte{
		"main.tf":      []byte("variable \"n\" { type = number }\noutput \"o\" { value = var.missing }\n"),
		"x.tfvars":     []byte("n = \"wrong\"\n"),
		"sub/y.tfvars": []byte("n = \"wrong\"\n"),
		"gone.tfvars":  nil,
		// Terraform reads this one by itself, so its preview is a pass of its own.
		"terraform.tfvars": []byte("n = \"wrong\"\n"),
	}
	count := map[string]int{}
	for _, d := range editorCaseFindings(t.Context(), t, root, files) {
		if d.Severity == "error" {
			count[d.File]++
		}
	}
	if !maps.Equal(count, map[string]int{"main.tf": 1, "x.tfvars": 1, "terraform.tfvars": 1}) {
		t.Fatal(count)
	}
}
