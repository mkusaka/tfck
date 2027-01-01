package analysis

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnapshotFilesAndQuery(t *testing.T) {
	root := languageTree(t, map[string]string{
		"main.tf":  "locals { from_disk = var.missing }\n",
		"fixed.tf": "locals { answer = false }\n",
	})
	opt := Options{Root: root, Files: map[string][]byte{
		"main.tf":          nil,
		"fixed.tf":         []byte(`locals { answer = sensitive("private value") }`),
		"drive:private.tf": []byte(`locals { not_loaded = var.missing }`),
	}, Query: "local.answer", Trace: true}
	if r := check(t, opt); len(r.Diagnostics) != 0 || r.Answer == nil || r.Answer.Kind != "query" || r.Answer.Nullability != "redacted" || !r.Answer.Sensitive {
		t.Fatalf("incorrect editor snapshot or query: %+v", r)
	}
	opt.Query = "local."
	if r := check(t, opt); r.Answer != nil || r.Errors != 1 || r.Diagnostics[0].Suppressible() {
		t.Fatalf("malformed query should report a syntax error: %+v", r)
	}
	opt.Root, opt.Files, opt.Query = filepath.Join(root, "not-yet-created"), nil, ""
	if _, err := Analyze(t.Context(), opt); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing disk root: %v", err)
	}
	opt.Files = map[string][]byte{"main.tf": []byte(`locals { n = 42 }`)}
	opt.Query = "local.n"
	if r := check(t, opt); len(r.Diagnostics) != 0 || r.Answer == nil || !r.Answer.Known || r.Answer.Type != "number" {
		t.Fatalf("unsaved module was not analyzed: %+v", r)
	}
}

func TestAnalyzeModesDoNotMix(t *testing.T) {
	const src = `variable "input" { type = number }
output "x" { value = var.input }
`
	root := languageTree(t, map[string]string{
		"main.tf": src,
		"run.tftest.hcl": `run "one" {
  variables { input = 1 }
  assert {
    condition = output.x == 2
    error_message = "unexpected output"
  }
}`,
		catalogLockName: `provider "registry.terraform.io/example/sample" {
  version = "1.0.0"
  hashes = ["h1:sample"]
}`,
	})
	for _, tc := range []struct {
		name            string
		cases, concrete bool
		fix             bool
		query           string
		lintLock, tests bool
	}{
		{"plain", false, false, false, "", false, false},
		{"scan", true, false, false, "", true, true},
		{"fix", true, false, true, "", false, true},
		{"query", true, false, false, "local.nope", true, false},
		{"concrete", true, true, false, "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := check(t, Options{Root: root, Cases: tc.cases, Concrete: tc.concrete, FixSources: tc.fix, Query: tc.query, IgnoreEnvironment: true})
			var lock, test bool
			for _, d := range r.Diagnostics {
				lock = lock || d.Code == "TFCK_LOCK"
				test = test || d.Code == "TFCK_TEST" && strings.Contains(d.Message, "assertion fails")
			}
			if lock != tc.lintLock || test != tc.tests || (r.Sources != nil) != tc.fix {
				t.Fatalf("mode selected unrelated analysis: %+v", r.Diagnostics)
			}
		})
	}
}

func TestDependsOnWholeObjects(t *testing.T) {
	var src strings.Builder
	src.WriteString(`variable "a" { type = map(string) }
locals { a = [1] }
resource "terraform_data" "source" { count = 1 }
`)
	want := map[string]string{}
	for _, tc := range []struct{ name, reference, code string }{
		{"managed", "terraform_data.source", ""},
		{"explicit_resource", "resource.terraform_data.source", ""},
		{"instance", "terraform_data.source[0]", ""},
		{"property", "terraform_data.source.id", "TFCK_META"},
		{"explicit_property", "resource.terraform_data.source.id", "TFCK_META"},
		{"function_call", `format("%s", var.a)`, "TFCK_META"},
		{"count_index", "count.index", "TFCK_META"},
		{"each_key", "each.key", "TFCK_META"},
		{"variable", "var.a", ""},
		{"local", "local.a", ""},
		{"variable_element", `var.a["field"]`, "TFCK_META"},
		{"local_element", "local.a[0]", "TFCK_META"},
		{"module_path", "path.module", ""},
		{"missing_var", "var.missing", "TFCK_REFERENCE"},
		{"missing_resource", "terraform_data.missing", "TFCK_REFERENCE"},
	} {
		fmt.Fprintf(&src, "resource \"terraform_data\" %q { depends_on = [%s] }\n", tc.name, tc.reference)
		if tc.code != "" {
			want["terraform_data."+tc.name] = tc.code
		}
	}
	for _, d := range check(t, snapshot(t, src.String())).Diagnostics {
		if w := want[d.Address]; d.Code != w || d.Severity != "error" {
			t.Errorf("%s: got %+v, want %q", d.Address, d, w)
		}
		delete(want, d.Address)
	}
	if len(want) != 0 {
		t.Fatalf("missing diagnostics: %v", want)
	}
}

func TestExplicitVarFileErrors(t *testing.T) {
	root := languageTree(t, map[string]string{
		"main.tf":    `variable "items" { type = map(number) }`,
		"bad.tfvars": "invalid {}\nitems = { a = 1, a = 2 }\nmissing = var.unknown\n",
	})
	r := check(t, Options{Root: root, Vars: []string{"bad.tfvars"}})
	for line, code := range map[int]string{1: "TFCK_EXPRESSION", 2: "TFCK_DUPLICATE_KEY", 3: "TFCK_EXPRESSION"} {
		got := false
		for _, d := range r.Diagnostics {
			got = got || d.Code == code && d.Range.File == "bad.tfvars" && d.Range.Line == line
		}
		if !got {
			t.Errorf("no %s on bad.tfvars:%d: %+v", code, line, r.Diagnostics)
		}
	}
}
