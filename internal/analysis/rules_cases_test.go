package analysis

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

const indexedModule = `variable "n" { type = number }
variable "name" {
  type    = string
  default = "a"
}
locals { v = ["a", "b", "c"][var.n] }
`

// warnings lists the findings as "file:line message" and checks that every ID
// is its own.
func warnings(t *testing.T, opt Options) []string {
	t.Helper()
	var out []string
	ids := map[string]bool{}
	for _, d := range check(t, opt).Diagnostics {
		if d.ID == "" || ids[d.ID] {
			t.Errorf("ID of %+v", d)
		}
		ids[d.ID] = true
		out = append(out, fmt.Sprintf("%s:%d %s", d.Range.File, d.Range.Line, d.Message))
	}
	return out
}

// Variable files override each other in the order in which Terraform reads
// them, and every other file adds to the automatic ones.
func TestVariableFilePrecedence(t *testing.T) {
	const auto = ", when Terraform loads its automatic variable files"
	const failed = "main.tf:6 Invalid index"
	for _, tc := range []struct {
		files map[string]string
		want  []string
	}{
		{map[string]string{"terraform.tfvars": "n = 9"}, []string{failed + auto}},
		{map[string]string{"terraform.tfvars": "n = 9", "terraform.tfvars.json": `{"n":0}`}, nil},
		{map[string]string{"terraform.tfvars.json": `{"n":9}`, "a.auto.tfvars": "n = 0"}, nil},
		{map[string]string{"a.auto.tfvars": "n = 0", "b.auto.tfvars.json": `{"n":9}`}, []string{failed + auto}},
		{map[string]string{"a.auto.tfvars": "n = 9", "b.auto.tfvars": "n = 0"}, nil},
		{map[string]string{"terraform.tfvars": "n = 9", "prod.tfvars": "name = \"b\""}, []string{failed + ", when using prod.tfvars, or when Terraform loads its automatic variable files"}},
		{map[string]string{"terraform.tfvars": "n = 0", "envs/prod.tfvars": "n = 9"}, []string{failed + ", when using envs/prod.tfvars"}},
		// A name with a dot in front is not a variable file.
		{map[string]string{".hidden.auto.tfvars": "n = 9"}, nil},
		{map[string]string{"a.tfvars": "n = 9", "b.tfvars": "n = 9", "c.tfvars": "n = 9", "d.tfvars": "n = 9"}, []string{failed + ", when using a.tfvars, or when using b.tfvars, or when using c.tfvars, and in 1 more cases"}},
	} {
		opt := withFiles(t, snapshot(t, indexedModule), tc.files)
		opt.Cases = true
		if got := warnings(t, opt); !slices.Equal(got, tc.want) {
			t.Errorf("%v: got %q, want %q", tc.files, got, tc.want)
		}
	}
}

// Terraform ignores a value without a variable. It is reported when it looks
// like a misspelled name, and files that cannot be read are errors.
func TestUndeclaredNamesInVariableFiles(t *testing.T) {
	for _, tc := range []struct{ file, content, want string }{
		{"x.tfvars", "nme = \"b\"", "name"},
		{"x.tfvars.json", `{"nme":"b"}`, "name"},
		{"envs/x.tfvars", "nme = \"b\"", "name"},
		{"terraform.tfvars", "nme = \"b\"", "name"},
		{"x.tfvars", "name = \"a\"\nnme = \"b\"", ""},
		{"x.tfvars", "unrelated_setting = 1", ""},
		{"x.txt", "nme = \"b\"", ""},
	} {
		opt := withFiles(t, snapshot(t, indexedModule), map[string]string{tc.file: tc.content})
		opt.Cases = true
		got := ""
		for _, d := range check(t, opt).Diagnostics {
			if d.Code == "TFCK_REFERENCE" {
				if got != "" || d.Severity != "warning" || d.Range.File != tc.file {
					t.Error("unexpected", d)
				}
				got = d.Suggestion
			}
		}
		if got != tc.want {
			t.Errorf("%s %q: suggestion %q, want %q", tc.file, tc.content, got, tc.want)
		}
	}
	for _, content := range []string{"n = ", "n = var.x", "n {}"} {
		opt := withFiles(t, snapshot(t, indexedModule), map[string]string{"x.tfvars": content})
		opt.Cases = true
		if r := check(t, opt); r.Errors == 0 {
			t.Errorf("%q: %+v", content, r.Diagnostics)
		}
	}
}

// Only inputs whose contract lists the values are split into cases.
func TestAssumedInputs(t *testing.T) {
	const use = "\nresource \"terraform_data\" \"d\" { count = %s ? 1 : 0 }\nlocals { x = terraform_data.d[0].id }"
	for _, tc := range []struct {
		variable, condition string
		want                []string
	}{
		{"type = bool", "var.x", []string{"var.x is false"}},
		{"default = true", "var.x", []string{"var.x is false"}},
		{"type = any\n default = false", "var.x", []string{"var.x is false", "every input with a default is omitted"}},
		{"type = string\n validation {\n condition = contains([\"on\", \"off\"], var.x)\n error_message = \"m\"\n }", "var.x == \"on\"", []string{"var.x is \"off\""}},
		{"type = bool\n sensitive = true", "var.x", nil},
		{"type = bool\n ephemeral = true", "var.x", nil},
		{"type = number", "var.x > 0", nil},
	} {
		opt := snapshot(t, "variable \"x\" {\n "+tc.variable+"\n}"+fmt.Sprintf(use, tc.condition))
		opt.Cases = true
		var got []string
		for _, d := range check(t, opt).Diagnostics {
			if _, when, ok := strings.Cut(d.Message, ", when "); ok {
				if d.Severity != "warning" || d.Certainty != "possible" {
					t.Error("a case is only possible:", d)
				}
				got = append(got, strings.Split(when, ", or when ")...)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.variable, got, tc.want)
		}
	}
	// A run changes nothing on disk.
	opt := snapshot(t, indexedModule)
	opt.Cases = true
	check(t, opt)
	if entries, err := os.ReadDir(opt.Root); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
