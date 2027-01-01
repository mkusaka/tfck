package analysis

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// Once an input comes from the environment, no finding or node repeats a
// value or a type.
func TestEnvironmentValuesStayPrivate(t *testing.T) {
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_VAR_delay", "987654")
	opt := snapshot(t, "variable \"delay\" { type = number }\nresource \"aws_sqs_queue\" \"q\" {\n delay_seconds = var.delay\n}")
	opt.Provider, opt.Concrete, opt.Query = reg, true, "var.delay"
	r := check(t, opt)
	data, err := json.Marshal([]any{r, r.Nodes, r.Answer})
	if err != nil || r.Errors == 0 || r.Answer == nil {
		t.Fatal(r, err)
	}
	if s := string(data); strings.Contains(s, "987654") || strings.Contains(s, `"expected"`) || strings.Contains(s, `"actual"`) {
		t.Fatal(s)
	}
	if r.Answer.Type != "redacted" || r.Answer.Nullability != "redacted" {
		t.Fatal(*r.Answer)
	}
	// A suggestion for a name comes from the source only.
	opt = snapshot(t, "variable \"delay\" { type = number }\nlocals { a = var.dela }")
	opt.Concrete = true
	if d := check(t, opt).Diagnostics; len(d) != 1 || d[0].Suggestion != "delay" {
		t.Fatal(d)
	}
}

func TestNodeNullability(t *testing.T) {
	const src = `variable "u" { type = string }
variable "s" {
  type      = string
  sensitive = true
  default   = "x"
}
locals {
  null    = null
  known   = 1
  built   = "a-${var.u}"
  unknown = var.u
  secret  = var.s
}`
	for address, want := range map[string]string{
		"local.null": "null", "local.known": "non_null", "local.built": "non_null",
		"local.unknown": "maybe_null", "local.secret": "redacted",
	} {
		opt := snapshot(t, src)
		opt.Query = address
		r := check(t, opt)
		if r.Answer == nil || r.Answer.Nullability != want || r.Answer.Sensitive != (want == "redacted") || r.Sources != nil {
			t.Errorf("%s: %+v", address, r.Answer)
		}
	}
	opt := snapshot(t, src)
	opt.FixSources = true
	if r := check(t, opt); string(r.Sources["main.tf"]) != src {
		t.Fatal("sources for repairs", r.Sources)
	}
}

// A finding in a shared module outside the root names the call in the root
// that reaches it, through nested calls too.
func TestFindingsNameTheCallOfSharedModules(t *testing.T) {
	root := t.TempDir() + "/root"
	opt := withFiles(t, Options{Root: root, Files: map[string][]byte{}}, map[string]string{
		"main.tf":                 "locals {}\nmodule \"a\" { source = \"../shared\" }",
		"../shared/main.tf":       "module \"b\" { source = \"./inner\" }\nlocals { x = var.nope }",
		"../shared/inner/main.tf": "locals { y = var.nope }",
	})
	opt.Files = map[string][]byte{"main.tf": opt.Files["main.tf"]}
	r := check(t, opt)
	if len(r.Diagnostics) != 2 {
		t.Fatal(r.Diagnostics)
	}
	for _, d := range r.Diagnostics {
		if d.ModuleCall.File != "main.tf" || d.ModuleCall.Line != 2 {
			t.Errorf("%s: %+v", d.Range.File, d.ModuleCall)
		}
	}
}

// Declarations without instances still report names that do not exist, in
// every place that can hold a reference.
func TestReferencesWithoutInstances(t *testing.T) {
	for _, tc := range []struct{ body, name string }{
		{"input = try(var.nope, 1)", "var.nope"},
		{"input = try(data.x.y.z, 1)", "data.x.y"},
		{"input = try(resource.terraform_data.nope.id, 1)", "terraform_data.nope"},
		{"input = [for resource in [] : resource.a.b]", ""},
		{"input = [[for resource in [] : 1], try(resource.terraform_data.nope.id, 1)]", "terraform_data.nope"},
		{"block { a = try(var.nope, 1) }", "var.nope"},
		{"block {\n inner { a = try(var.nope, 1) }\n }", "var.nope"},
		{"block { source = try(var.nope, 1) }", "var.nope"},
		{"dynamic \"b\" {\n for_each = try(var.nope, [])\n content {}\n }", "var.nope"},
		{"dynamic \"b\" {\n for_each = []\n labels = [try(var.nope, b.key)]\n content {}\n }", "var.nope"},
		{"dynamic \"b\" {\n for_each = []\n content { a = try(var.nope, b.value) }\n }", "var.nope"},
		{"dynamic \"b\" {\n for_each = []\n iterator = resource\n content { a = resource.value.x }\n }", ""},
		{"lifecycle {\n ignore_changes = [input]\n create_before_destroy = true\n }", ""},
		{"lifecycle {\n precondition {\n condition = try(var.nope, true)\n error_message = \"m\"\n }\n }", "var.nope"},
		{"provisioner \"local-exec\" {\n when = destroy\n on_failure = continue\n command = \"x\"\n }", ""},
	} {
		for _, kind := range []string{"count = 0", "for_each = {}"} {
			src := "resource \"terraform_data\" \"a\" {\n " + kind + "\n " + tc.body + "\n}"
			var got []string
			for _, d := range check(t, snapshot(t, src)).Diagnostics {
				if d.Code == "TFCK_REFERENCE" {
					name, _, _ := strings.Cut(strings.TrimPrefix(d.Message, "Undeclared reference "), ". ")
					got = append(got, name)
				}
			}
			if strings.Join(got, " ") != tc.name {
				t.Errorf("%s, %s: got %q, want %q", kind, tc.body, got, tc.name)
			}
		}
	}
}

func TestSuggestionsMatchTheKind(t *testing.T) {
	const head = "variable \"queue\" { type = string }\nlocals { qeue_local = 1 }\nresource \"terraform_data\" \"queue\" {}\n"
	for reference, want := range map[string]string{
		"var.queu": "queue", "local.qeue_loca": "qeue_local", "terraform_data.queu": "queue", "module.queue": "",
	} {
		d := check(t, snapshot(t, head+"locals { a = "+reference+" }")).Diagnostics
		if len(d) != 1 || d[0].Code != "TFCK_REFERENCE" || d[0].Suggestion != want {
			t.Errorf("%s: %+v", reference, d)
		}
	}
}
