package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Only a validation that every accepted value must pass narrows an input.
func TestValuesAcceptedInputs(t *testing.T) {
	for condition, want := range map[string]bool{
		"var.x != null": true, "null != var.x": true, "(var.x != null)": true, "var.x != null && var.x != var.y": true,
		"var.x != var.y && (var.y == null && null != var.x)": true,
		"var.x != null || var.y":                             false, "var.x == null": false, "var.x != var.y": false, "var.y != null": false,
	} {
		r := check(t, snapshot(t, fmt.Sprintf(`
variable "x" {
  type = string
  validation {
    condition     = %s
    error_message = "x"
  }
}
variable "y" { type = string }
output "v" {
  value = 1
  precondition {
    condition     = var.x != null
    error_message = "x"
  }
}
`, condition)))
		decided := !slices.ContainsFunc(r.Diagnostics, func(d Diagnostic) bool { return d.Code == "TFCK_CONDITION" && d.Range.Line > 12 })
		if decided != want {
			t.Errorf("%s: non-null = %t", condition, decided)
		}
	}
}

// Terraform reads primitive inputs from the environment literally and others
// as expressions, and ignores the environment for undeclared names.
func TestValuesEnvironmentInputs(t *testing.T) {
	t.Setenv("TF_VAR_text", "[1")
	t.Setenv("TF_VAR_list", "[1")
	t.Setenv("TF_VAR_call", "max(1)")
	t.Setenv("TF_VAR_undeclared", "[1")
	opt := snapshot(t, `
variable "text" { type = string }
variable "list" { type = list(number) }
variable "call" { type = any }
`)
	opt.Concrete = true
	got := []string{}
	for _, d := range check(t, opt).Diagnostics {
		got = append(got, d.Code+" "+d.Message)
	}
	slices.Sort(got)
	want := []string{"TFCK_TYPE Invalid HCL expression in TF_VAR_call", "TFCK_TYPE Invalid HCL expression in TF_VAR_list"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	opt.IgnoreEnvironment = true
	if got := valuesCodes(check(t, opt)); !slices.Equal(got, []string{"TFCK_REQUIRED", "TFCK_REQUIRED", "TFCK_REQUIRED"}) {
		t.Errorf("ignored environment: %v", got)
	}
}

// Automatic files come first, in Terraform's order, then the given ones.
// Open buffers add and remove files.
func TestValuesInputPaths(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"terraform.tfvars", "b.auto.tfvars", "gone.auto.tfvars", "other.tfvars"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("disk"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "dir.auto.tfvars"), 0700); err != nil {
		t.Fatal(err)
	}
	opt := Options{Root: root, Concrete: true, Vars: []string{"z.tfvars"}, Files: map[string][]byte{
		"gone.auto.tfvars": nil, "a.auto.tfvars.json": []byte("{}"), "terraform.tfvars.json": []byte("{}"),
		"sub/c.auto.tfvars": []byte(""), "main.tf": []byte("buffer"),
	}}
	want := "terraform.tfvars terraform.tfvars.json a.auto.tfvars.json b.auto.tfvars z.tfvars"
	if got := strings.Join(opt.inputPaths(), " "); got != want {
		t.Errorf("paths = %s", got)
	}
	for path, want := range map[string]string{"terraform.tfvars": "disk", "main.tf": "buffer", filepath.Join(root, "main.tf"): "buffer", "gone.auto.tfvars": ""} {
		got, err := opt.inputBytes(path)
		if string(got) != want || (err != nil) != (want == "") {
			t.Errorf("%s = %q, %v", path, got, err)
		}
	}
	opt.Concrete = false
	if got := opt.inputPaths(); !slices.Equal(got, opt.Vars) {
		t.Errorf("symbolic paths = %v", got)
	}
}

// A directory can exist only in editor buffers, but not behind a symlink or a
// file.
func TestValuesVirtualDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	m := &module{session: &session{Options: Options{Files: map[string][]byte{
		"new/main.tf": {}, "link/new/main.tf": {}, "file/main.tf": {}, "deleted/main.tf": nil, "notes/readme.md": {}, "hidden/.main.tf": {},
	}}}}
	for dir, want := range map[string]bool{"new": true, "link/new": false, "file": false, "deleted": false, "notes": false, "hidden": false, "absent": false} {
		if got := m.hasVirtualDir(root, filepath.FromSlash(dir)); got != want {
			t.Errorf("%s = %t", dir, got)
		}
	}
}
