package analysis

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const feedbackChild = `variable "feedback" { type = number }
output "independent" { value = 1 }
output "used" { value = var.feedback }
`

func TestModuleFeedback(t *testing.T) {
	for _, tc := range []struct {
		name, meta, access, setup, argument, child string
	}{
		{"direct", "", ".independent", "", "module.child.independent", feedbackChild},
		{"resource", "", ".independent", `resource "terraform_data" "caller" { input = module.child.independent }`, "terraform_data.caller.input", feedbackChild},
		{"count", "count = 2", "[1].independent", "", "module.child[1].independent", feedbackChild},
		{"for_each", "for_each = { a = 1, b = 2 }", `["b"].independent`, "", `module.child["b"].independent`, feedbackChild},
		{"dynamic index", "for_each = { a = 1, b = 2 }", `["b"].independent`, "", "module.child[each.key].independent", feedbackChild},
		{"splat", "count = 2", "[1].independent", "", "sum(module.child[*].independent) - 1", feedbackChild},
		{"nested", "", ".independent", "", "module.child.independent", `variable "feedback" { type = number }
module "nested" {
  source = "./nested"
  feedback = var.feedback
}
output "independent" { value = module.nested.independent }
output "used" { value = module.nested.used }
`},
		{"ordered through independent output", "depends_on = [terraform_data.order]", ".independent", `module "other" {
  source = "./other"
  feedback = module.child.independent
}
resource "terraform_data" "order" { input = module.other.independent }`, "1", feedbackChild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := snapshot(t, `module "child" {
  source = "./child"
  `+tc.meta+`
  feedback = `+tc.argument+`
}
`+tc.setup+`
output "result" { value = module.child`+tc.access+` }
`)
			o.Files["child/main.tf"] = []byte(tc.child)
			o.Files["child/nested/main.tf"] = []byte(feedbackChild)
			o.Files["other/main.tf"] = []byte(feedbackChild)
			// Both the consumer and the unrelated output must retain their values.
			o.Query = "module.child" + strings.TrimSuffix(tc.access, ".independent") + ".used == 1 ? 1 : null"
			r := check(t, o)
			if r.Errors != 0 || r.Answer == nil || !r.Answer.Known || r.Answer.Nullability != "non_null" {
				t.Fatalf("answer: %+v; findings: %+v", r.Answer, r.Diagnostics)
			}
		})
	}
}

func TestModuleFeedbackFindings(t *testing.T) {
	for _, tc := range []struct{ name, arg, meta, setup, code, file string }{
		{"real feedback", "module.child.used", "", "", "TFCK_CYCLE", "child/main.tf"},
		{"count dependency", "1", "count = module.child[0].independent", "", "TFCK_CYCLE", "main.tf"},
		{"for_each dependency", "1", `for_each = { (module.child["one"].independent) = 1 }`, "", "TFCK_CYCLE", "main.tf"},
		{"ordering dependency", "1", "depends_on = [terraform_data.caller]", `resource "terraform_data" "caller" { input = module.child.independent }`, "TFCK_CYCLE", "main.tf"},
		{"module completion dependency", "module.next.independent", "", `module "first" {
  source = "./next"
  feedback = 1
  depends_on = [module.child]
}
module "next" {
  source = "./next"
  feedback = 1
  depends_on = [module.child]
}`, "TFCK_CYCLE", "main.tf"},
		{"unreferenced resource", "module.child[each.key].independent", "for_each = var.items", `variable "items" { type = map(number) }`, "TFCK_REFERENCE", "child/main.tf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := snapshot(t, `module "child" {
  source = "./child"
  `+tc.meta+`
  feedback = `+tc.arg+`
}
`+tc.setup+"\n")
			o.Files["child/main.tf"] = []byte(feedbackChild)
			o.Files["next/main.tf"] = []byte(feedbackChild)
			if tc.name == "module completion dependency" {
				o.Files["child/main.tf"] = []byte(`variable "feedback" { type = number }
output "independent" { value = 1 }
resource "terraform_data" "uses_feedback" { input = var.feedback }
`)
			}
			if tc.name == "unreferenced resource" {
				o.Files["child/main.tf"] = []byte(feedbackChild + `resource "terraform_data" "unchecked" { input = var.missing }`)
			}
			r := check(t, o)
			if r.Errors != 1 || !reflect.DeepEqual(r, check(t, o)) {
				t.Fatalf("want one stable error: %+v", r.Diagnostics)
			}
			for _, d := range r.Diagnostics {
				if d.Severity != "error" {
					continue
				}
				if d.Code != tc.code || d.Range.File != tc.file || tc.code == "TFCK_REFERENCE" && d.Certainty != "possible" {
					t.Errorf("unexpected finding: %+v", d)
				}
			}
		})
	}
}

func TestUnavailableModuleWithUnknownExpansion(t *testing.T) {
	for _, meta := range []string{"count = var.pick ? 1 : 0", "for_each = var.items"} {
		o := snapshot(t, `variable "pick" { type = bool }
variable "items" { type = map(string) }
module "missing" {
  source = "./missing"
  `+meta+`
}
output "result" { value = module.missing }
`)
		r := check(t, o)
		if r.Errors != 0 || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_MODULE" {
			t.Fatalf("%s: %+v", meta, r.Diagnostics)
		}
	}
}

func TestModuleProjectionRetainsOutputNames(t *testing.T) {
	o := snapshot(t, `module "child" { source = "./child" }
locals { result = module.child.independen }
`)
	o.Files["child/main.tf"] = []byte(`output "independent" { value = 1 }
output "other" { value = 2 }
`)
	r := check(t, o)
	if r.Errors != 1 || r.Diagnostics[0].Suggestion != "independent" || r.Diagnostics[0].Expected != "independent, other" {
		t.Fatal(r.Diagnostics)
	}
}

func TestModuleProjectionRedactsMarkedInstance(t *testing.T) {
	for _, flag := range []string{"sensitive", "ephemeral"} {
		o := snapshot(t, `variable "pick" { type = bool }
variable "hidden" {
  type = object({ private_marker = number })
  `+flag+` = true
}
module "child" {
  source = "./child"
  count = var.pick ? 1 : 0
  hidden = var.hidden
}
locals { value = module.child[0].result }
`)
		child := `variable "hidden" { type = any }
output "result" { value = var.hidden }
`
		if flag == "ephemeral" {
			child = `variable "hidden" {
 type = any
 ephemeral = true
}
output "result" {
 value = var.hidden
 ephemeral = true
}
`
		}
		o.Files["child/main.tf"] = []byte(child)
		o.Query = "local.value"
		r := check(t, o)
		raw, _ := json.Marshal([]any{r, r.Nodes})
		if r.Errors != 0 || r.Answer == nil || !r.Answer.Sensitive || strings.Contains(string(raw), "private_marker") {
			t.Fatal(string(raw))
		}
	}
}

func TestVirtualModuleProjectionKeepsPublicOutputUnmarked(t *testing.T) {
	o := snapshot(t, `variable "items" { type = map(string) }
module "child" {
  source = "./child"
  for_each = var.items
}
resource "terraform_data" "use" { for_each = module.child["one"].keys }
`)
	o.Files["child/main.tf"] = []byte(`output "keys" { value = toset(["key"]) }
output "secret" { value = sensitive({ private_marker = 1 }) }
`)
	o.Query = `module.child["one"].keys`
	r := check(t, o)
	if r.Errors != 0 || r.Answer == nil || r.Answer.Sensitive {
		t.Fatalf("answer: %+v; findings: %+v", r.Answer, r.Diagnostics)
	}
}

func TestExpansionReferencesThroughModuleInstances(t *testing.T) {
	for _, tc := range []struct{ expr, want string }{
		{"var.names", ""},
		{"terraform_data.seed[*].id", "TFCK_APPLY_KEYS"},
	} {
		o := snapshot(t, `variable "names" { type = list(string) }
resource "terraform_data" "seed" {}
module "forward" {
  source = "./child"
  for_each = { one = `+tc.expr+` }
  names = each.value
}
resource "terraform_data" "use" { for_each = module.forward["one"].names }
`)
		o.Files["child/main.tf"] = []byte(`variable "names" { type = list(string) }
output "names" { value = toset(var.names) }
`)
		assertExpansionDiagnostic(t, check(t, o), "terraform_data.use", tc.want)
	}
}

func TestModuleFeedbackRespectsLimits(t *testing.T) {
	o := snapshot(t, "")
	dir := ""
	for depth := range 34 {
		file := dir + "main.tf"
		o.Files[file] = []byte(`module "next" {
  source = "./next"
  feedback = module.next.independent
}
output "independent" { value = 1 }
output "used" { value = max(module.next.used, module.next.used) }
`)
		if depth > 0 {
			o.Files[file] = append(o.Files[file], []byte("variable \"feedback\" { type = number }\n")...)
		}
		dir += "next/"
	}
	r := check(t, o)
	if r.Errors != 0 || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_MODULE" || r.Diagnostics[0].Range.File != strings.Repeat("next/", 33)+"main.tf" {
		t.Fatal(r.Diagnostics)
	}
	o.Files["next/main.tf"] = []byte(feedbackChild + `module "large" {
  source = "./next"
  count = 50000
  feedback = 1
}
output "unused" { value = module.large }
`)
	r = check(t, o)
	if r.Errors != 0 || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_LIMIT" || r.Diagnostics[0].Range.File != "next/main.tf" {
		t.Fatal(r.Diagnostics)
	}
}

func TestConditionalInstanceTypes(t *testing.T) {
	for _, tc := range []struct {
		name, expr string
		errors     int
	}{
		{"module instances", "var.pick ? module.left[0].value : module.right[0].value", 0},
		{"one optional instance", "var.pick ? local.optional_value : module.right_fixed[0].value", 0},
		{"values from for_each", `var.pick ? module.by_key["one"].value : module.right_fixed[0].value`, 0},
		{"resource instances", "var.pick ? terraform_data.left[0].input : terraform_data.right[0].input", 0},
		{"ordinary mismatch", "var.pick ? { x = [] } : { y = {} }", 1},
		{"known instances", "var.pick ? module.fixed[0].value : module.right_fixed[0].value", 1},
		{"guaranteed instance with unknown count", "var.pick ? module.guaranteed[0].value : module.right_fixed[0].value", 1},
		{"mismatch independent of instance", "var.pick ? [module.left[0].value] : false", 1},
		{"mismatch independent of aliased instance", "var.pick ? local.tuple : false", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := snapshot(t, `variable "pick" { type = bool }
variable "items" { type = map(string) }
locals {
  optional_value = module.left[0].value
  tuple = [local.optional_value]
}
module "by_key" {
  source = "./left"
  for_each = var.items
}
module "left" {
  source = "./left"
  count = var.pick ? 1 : 0
}
module "right" {
  source = "./right"
  count = var.pick ? 0 : 1
}
module "fixed" {
  source = "./left"
  count = 1
}
module "right_fixed" {
  source = "./right"
  count = 1
}
module "guaranteed" {
  source = "./left"
  count = var.pick ? 1 : 2
}
resource "terraform_data" "left" {
  count = var.pick ? 1 : 0
  input = module.fixed[0].value
}
resource "terraform_data" "right" {
  count = var.pick ? 0 : 1
  input = module.right_fixed[0].value
}
output "selected" { value = `+tc.expr+` }
`)
			o.Files["left/main.tf"] = []byte(`output "value" { value = { x = [] } }`)
			o.Files["right/main.tf"] = []byte(`output "value" { value = { y = {} } }`)
			r := check(t, o)
			if r.Errors != tc.errors {
				t.Fatalf("want %d errors, got %+v", tc.errors, r.Diagnostics)
			}
			for _, d := range r.Diagnostics {
				if d.Severity == "error" && d.Message != "Inconsistent conditional result types" {
					t.Errorf("unexpected error: %+v", d)
				}
			}
		})
	}
}
