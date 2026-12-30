package main

import (
	"os"
	"reflect"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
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
