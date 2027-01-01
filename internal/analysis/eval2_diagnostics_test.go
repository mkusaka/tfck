package analysis

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestEval2DuplicateObjectKeys(t *testing.T) {
	for _, tc := range []struct {
		expr string
		keys []string
	}{
		{`([{ name = 1, "name" = 2 }, { x = { inner = 1, "inner" = 2 } }])`, []string{`"name"`, `"inner"`}},
		{`{ left = { name = 1 }, right = { name = 2 } }`, nil},
		{`{ (sensitive("private")) = 1, (sensitive("private")) = 2 }`, nil},
		{`{ (var.key) = 1, (var.key) = 2 }`, nil},
	} {
		src := `variable "key" { type = string }` + "\nlocals { value = " + tc.expr + " }\n"
		line := strings.Split(src, "\n")[1]
		var got []string
		for _, d := range check(t, snapshot(t, src)).Diagnostics {
			if d.Code == "TFCK_DUPLICATE_KEY" {
				if d.Range.Line != 2 || d.Range.EndLine != 2 || d.Range.Column < 1 || d.Range.EndColumn > len(line)+1 || d.Range.EndColumn < d.Range.Column {
					t.Fatalf("wrong duplicate-key range: %+v", d.Range)
				}
				got = append(got, line[d.Range.Column-1:d.Range.EndColumn-1])
			}
			if d.Code == "TFCK_EVAL" || strings.Contains(d.Message, "private") {
				t.Errorf("unexpected evaluation failure or disclosure: %+v", d)
			}
		}
		if strings.Join(got, ",") != strings.Join(tc.keys, ",") {
			t.Errorf("%s: duplicate keys at %q, want %q", tc.expr, got, tc.keys)
		}
	}
}

func TestEval2TypedOutputDefaults(t *testing.T) {
	opt := childSnapshot(t, `module "child" { source = "./child" }
output "result" {
  value = module.child.record.name
  precondition {
    condition = module.child.record.name == "fallback"
    error_message = "The output type supplies the default."
  }
}`)
	opt.Files["child/main.tf"] = []byte(`output "record" {
  type = object({ name = optional(string, "fallback") })
  value = { name = null }
}`)
	if r := check(t, opt); len(r.Diagnostics) != 0 {
		t.Fatalf("optional output default was not applied: %+v", r.Diagnostics)
	}
}

func TestEval2OutputDependencyMustNameObject(t *testing.T) {
	const src = `resource "terraform_data" "thing" {}
output "result" {
  value = "value"
  depends_on = [terraform_data.thing.id]
}`
	if got := found(t, snapshot(t, src), "TFCK_META"); got != "TFCK_META 4" {
		t.Errorf("output depends_on must refer to the entire instance: %s", got)
	}
}

func TestEval2DefaultOrigins(t *testing.T) {
	const src = `variable "defaulted" {
  type = string
  nullable = false
  default = "fallback"
}
variable "nullable" {
  type = string
  default = "fallback"
}
variable "omitted" {
  type = string
  default = "fallback"
}
variable "required" { type = string }
output "result" { value = [var.defaulted, var.nullable, var.omitted] }
`
	for _, concrete := range []bool{false, true} {
		opt := snapshot(t, src)
		opt.Concrete, opt.IgnoreEnvironment = concrete, true
		if concrete {
			opt = withFiles(t, opt, map[string]string{"values.tfvars": "defaulted = null\nnullable = null\n"})
			opt.Vars = []string{"values.tfvars"}
		}
		want := map[string][2]string{"var.defaulted": {"symbolic_input", "non_null"}, "var.nullable": {"symbolic_input", "maybe_null"}, "var.omitted": {"symbolic_input", "maybe_null"}, "var.required": {"symbolic_input", "maybe_null"}}
		if concrete {
			want = map[string][2]string{"var.defaulted": {"default_on_null", "non_null"}, "var.nullable": {"assignment", "null"}, "var.omitted": {"default", "non_null"}, "var.required": {"missing", "maybe_null"}}
		}
		for _, n := range check(t, opt).Nodes {
			if expected, ok := want[n.Address]; ok {
				if n.Origin != expected[0] || n.Nullability != expected[1] || n.Type != "string" {
					t.Errorf("concrete %t: %s = %+v, want %v", concrete, n.Address, n, expected)
				}
				delete(want, n.Address)
			}
		}
		if len(want) != 0 {
			t.Errorf("concrete %t: missing nodes %v", concrete, want)
		}
	}
}

func TestEval2InputConversionDetails(t *testing.T) {
	for _, tc := range []struct {
		flag, expr, actual string
	}{
		{"", `{ field = 1 }`, "object({field=number})"},
		{"sensitive = true", `{ hidden_field = 1 }`, ""},
		{"ephemeral = true", `{ hidden_field = 1 }`, ""},
	} {
		src := fmt.Sprintf("variable \"input\" {\n type = number\n %s\n}\n", tc.flag)
		opt := withFiles(t, snapshot(t, src), map[string]string{"inputs.tfvars": "input = " + tc.expr})
		opt.Concrete, opt.IgnoreEnvironment, opt.Vars = true, true, []string{"inputs.tfvars"}
		r := check(t, opt)
		if r.Errors != 1 || len(r.Diagnostics) != 1 {
			t.Fatalf("%s: %+v", tc.flag, r.Diagnostics)
		}
		d := r.Diagnostics[0]
		if d.Code != "TFCK_TYPE" || d.Expected != "number" || d.Actual != tc.actual || d.Range.File != "inputs.tfvars" || len(d.Related) != 1 || d.Related[0].File != "main.tf" {
			t.Errorf("%s: wrong diagnostic: %+v", tc.flag, d)
		}
		if raw, err := json.Marshal(r); err != nil || strings.Contains(string(raw), "hidden_field") {
			t.Fatalf("%s: report disclosed a private input type (%v)", tc.flag, err)
		}
	}
}

func TestEval2EnvironmentErrors(t *testing.T) {
	for _, tc := range []struct{ raw, code, message string }{
		{`null`, "TFCK_NULL", "TF_VAR_eval2_input cannot be null"},
		{`[{ hidden_field = 1 }]`, "TFCK_TYPE", "TF_VAR_eval2_input does not match type constraint"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Setenv("TF_VAR_eval2_input", tc.raw)
			opt := snapshot(t, `variable "eval2_input" {
  type = list(number)
  nullable = false
}`)
			opt.Concrete = true
			r := check(t, opt)
			if r.Errors != 1 || len(r.Diagnostics) != 1 {
				t.Fatalf("expected an input error: %+v", r.Diagnostics)
			}
			d := r.Diagnostics[0]
			if d.Code != tc.code || d.Message != tc.message || d.Actual != "" || d.Range.Line != 1 {
				t.Errorf("wrong environment diagnostic: %+v", d)
			}
		})
	}
}

func TestEval2OptionalDiagnosticDifferentiatesOperandAndTraversal(t *testing.T) {
	const src = `variable "record" {
  type = object({ item = optional(object({ label = string })), value = optional(string) })
}
locals {
  a = var.record.item.label
  b = upper(var.record.value)
  c = var.record.value
  d = 1 + "not a number"
}`
	got := map[int]Diagnostic{}
	for _, d := range check(t, snapshot(t, src)).Diagnostics {
		if d.Code == "TFCK_OPTIONAL_USE" || d.Code == "TFCK_EXPRESSION" {
			if _, duplicate := got[d.Range.Line]; duplicate {
				t.Fatalf("duplicate finding: %+v", d)
			}
			got[d.Range.Line] = d
		}
	}
	for line, want := range map[int]string{5: "a non-null object", 6: "a non-null value"} {
		if d := got[line]; d.Code != "TFCK_OPTIONAL_USE" || d.Certainty != "possible" || d.Actual != "null when omitted" || d.Expected != want {
			t.Errorf("line %d: expected %q, got %+v", line, want, d)
		}
	}
	if len(got) != 3 || got[8].Code != "TFCK_EXPRESSION" || got[8].Certainty != "definite" {
		t.Fatalf("only the optional operands should be possible findings: %+v", got)
	}
}

func TestEval2AttributeRepairNeedsFixedShape(t *testing.T) {
	for _, tc := range []struct {
		typeConstraint string
		value          string
		ambiguous      bool
	}{
		{`list(object({ name = string }))`, `[for x in var.input : x.nam]`, false},
		{`any`, `[for x in var.input : x.nam]`, true},
		{`list(object({ name = string }))`, `[for x in var.input : [for y in [x] : y.nam]]`, false},
		{`any`, `[for x in var.input : [for y in [x] : y.nam]]`, true},
	} {
		src := fmt.Sprintf("variable \"input\" {\n type = %s\n default = [{ name = \"value\" }]\n}\noutput \"result\" { value = %s }\n", tc.typeConstraint, tc.value)
		opt := snapshot(t, src)
		opt.Concrete, opt.IgnoreEnvironment, opt.FixSources = true, true, true
		r := check(t, opt)
		if r.Errors != 1 || len(r.Diagnostics) != 1 {
			t.Fatalf("%s %s: %+v", tc.typeConstraint, tc.value, r.Diagnostics)
		}
		d := r.Diagnostics[0]
		if d.Code != "TFCK_EXPRESSION" || d.Range.Line != 5 || d.Suggestion != "name" || d.AmbiguousSuggestion != tc.ambiguous {
			t.Errorf("%s %s: wrong repair details: %+v", tc.typeConstraint, tc.value, d)
		}
	}
}
