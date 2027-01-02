package analysis

import (
	"strings"
	"testing"
)

func TestRepairableExpressionDiagnostics(t *testing.T) {
	o := snapshot(t, `variable "settings" { type = object({name=string, port=number}) }
variable "items" { type = list(object({name=string})) }
variable "enabled" { type = bool }
locals { config = {name="sample", port=42} }
module "worker" { source = "./child" }
resource "sample_item" "worker" {}
data "sample_item" "worker" {}
`)
	o.Files["child/main.tf"] = []byte(`output "name" { value = "sample" }`)
	for _, tc := range []struct {
		expr, message, suggestion, expected, actual string
		possible                                    bool
	}{
		{"local.config.naem", "Unsupported attribute", "name", "name, port", "", false},
		{"var.settings.naem", "Unsupported attribute", "name", "name, port", "", false},
		{"module.worker.naem", "Unsupported attribute", "name", "name", "", false},
		{"[for item in [{name=1}] : item.naem]", "Unsupported attribute", "name", "name", "", false},
		{"[for item in var.items : item.naem]", "Unsupported attribute", "name", "name", "", true},
		{"{for item in var.items : item.naem => item.name}", "Unsupported attribute", "name", "name", "", true},
		{`[for item in var.items : item.name if item.naem != ""]`, "Unsupported attribute", "name", "name", "", true},
		{"local.config.unrelated", "Unsupported attribute", "", "name, port", "", false},
		{"try(var.settigns, null)", "Undeclared reference", "settings", "", "", false},
		{"local.confg", "Undeclared reference", "config", "", "", false},
		{"module.workre", "Undeclared reference", "worker", "", "", false},
		{"sample_item.workre.id", "Undeclared reference", "worker", "", "", false},
		{"data.sample_item.workre.id", "Undeclared reference", "worker", "", "", false},
		{"data.sample_itm.worker.id", "Undeclared reference", "data.sample_item.worker", "", "", false},
		{"sample_itm.worker.id", "Undeclared reference", "sample_item.worker", "", "", false},
		{"length(local.config.port)", "Error in function call", "", "string, list, tuple, set, map or object", "number", false},
		{"upper(local.config)", "Invalid function argument", "", "string", "object({name=string, port=number})", false},
		{`timeadd(timestamp(), "7d")`, "Invalid function argument", "", "", `"7d"`, false},
		{`format("%s-%y", timestamp(), 1)`, "Unsupported format verb", "", "a verb such as %s, %d or %v", "%y", false},
		{`cidrsubnets("10.0.0.0/16", local.config)`, "Invalid function argument", "", "number", "object({name=string, port=number})", false},
		{"local.config + 1", "Invalid operand", "", "number", "object({name=string, port=number})", false},
		{"var.enabled ? local.config : 1", "Inconsistent conditional result types", "", "object({name=string, port=number})", "number", false},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			o.Query = tc.expr
			r := check(t, o)
			for _, d := range r.Diagnostics {
				if strings.Contains(d.Message, tc.message) {
					if d.Suggestion != tc.suggestion || d.Expected != tc.expected || d.Actual != tc.actual || d.Severity != "error" || (d.Certainty == "possible") != tc.possible {
						t.Fatal(d)
					}
					for _, name := range []string{"naem", "unrelated", "var.settigns", "local.confg", "module.workre", "sample_item.workre", "sample_itm.worker"} {
						if strings.Contains(tc.expr, name) && !strings.Contains(d.Message, name) {
							t.Fatalf("message does not name %s: %s", name, d.Message)
						}
					}
					return
				}
			}
			t.Fatal(r.Diagnostics)
		})
	}
	for _, expr := range []string{"local.config.name", "var.settings.port", "module.worker.name", "[for item in var.items : item.name]", "try(local.config.naem, null)", "can(module.worker.naem)", "[for item in [] : item.naem]", "[for item in var.items : item.naem if false]", "sample_item.worker.id"} {
		o.Query = expr
		if r := check(t, o); r.Errors != 0 {
			t.Fatalf("valid %s: %v", expr, r.Diagnostics)
		}
	}
}

func TestAttributeDetailsCap(t *testing.T) {
	o := snapshot(t, "")
	o.Query = `({a=1,b=1,c=1,d=1,e=1,f=1,g=1,h=1,zebra=1,"invalid/key"=1}).zebar`
	r := check(t, o)
	if r.Errors != 1 || r.Diagnostics[0].Expected != "a, b, c, d, e, f, g, h, ..." || r.Diagnostics[0].Suggestion != "zebra" {
		t.Fatal(r.Diagnostics)
	}
}

func TestRepairableDetailsRedactObjectKeys(t *testing.T) {
	o := snapshot(t, `locals { config = {"private/key"="value", name="sample"} }`)
	o.Query = "local.config"
	if got := check(t, o).Answer.Type; got != "object({name=string, <redacted>=string})" {
		t.Fatal(got)
	}
	for _, expr := range []string{`sensitive({private_key=1}).typo`, `[for item in sensitive([{private_key=1}]) : item.typo]`, `length([for item in sensitive([{private_key=1}]) : item.typo])`, `length([for row in sensitive([[{private_key=1}]]) : [for item in row : item.typo]])`} {
		o.Query = expr
		r := check(t, o)
		if r.Errors != 1 || r.Diagnostics[0].Expected != "" || r.Diagnostics[0].Suggestion != "" {
			t.Fatal(r.Diagnostics)
		}
	}
}
