package analysis

import (
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Patterns from published modules. terraform plan 1.15.0 accepts every row
// with an empty code and rejects the others.
func TestPublishedModulePatterns(t *testing.T) {
	for _, tc := range []struct{ name, source, code string }{
		{"long resource form", "resource \"terraform_data\" \"a\" { input = \"x\" }\noutput \"o\" { value = resource.terraform_data.a.input }\nresource \"terraform_data\" \"b\" { depends_on = [resource.terraform_data.a] }", ""},
		{"long form of an undeclared resource", `output "o" { value = resource.terraform_data.missing.input }`, "TFCK_REFERENCE"},
		{"iterator named resource", `output "o" { value = [for resource in [{ a = { b = 1 } }] : resource.a.b] }`, ""},
		{"lookup in an object built by for", "variable \"ctx\" {\n  type = object({ a = optional(map(string), {}) })\n  default = {}\n}\nvariable \"k\" { default = \"h\" }\nlocals { c = { for k, v in var.ctx : k => { for x, y in v : x => y } } }\noutput \"o\" { value = lookup(local.c, var.k, \"fallback\") }", ""},
		{"lookup in a typed map", "variable \"m\" {\n  type = map(list(string))\n  default = {}\n}\noutput \"o\" { value = lookup(var.m, \"k\", \"x\") }", "TFCK_EXPRESSION"},
		{"lookup next to a sensitive attribute", "locals { m = { one = { pw = sensitive(\"x\"), v = { a = 1 } } } }\nresource \"terraform_data\" \"a\" { for_each = { for k, v in lookup(local.m.one, \"v\", {}) : k => v } }", ""},
		{"block for an attribute that the element lacks", "resource \"terraform_data\" \"a\" {}\nlocals { m = { (terraform_data.a.id) = { a = 1 } } }\nresource \"terraform_data\" \"b\" {\n  for_each = { for k, v in local.m : \"x\" => v }\n  input = lookup(each.value, \"b\", null) != null ? each.value.b : 0\n}", ""},
		{"lookup of a sensitive attribute", "locals { m = { pw = sensitive(\"x\") } }\noutput \"o\" { value = lookup(local.m, \"pw\", \"\") }", "TFCK_SENSITIVE"},
		{"sensitive lookup key", "locals { m = { pw = \"x\" } }\noutput \"o\" { value = lookup(local.m, sensitive(\"pw\"), \"\") }", "TFCK_SENSITIVE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := check(t, snapshot(t, tc.source+"\n"))
			got := ""
			for _, d := range r.Diagnostics {
				if d.Severity == "error" {
					got = d.Code
				}
			}
			if got != tc.code {
				t.Fatalf("got %q, want %q: %+v", got, tc.code, r.Diagnostics)
			}
		})
	}
}

func TestShortenResourceReferences(t *testing.T) {
	f, ds := hclsyntax.ParseConfig([]byte(`
a = resource.x_y.b.id
dynamic "rule" {
  iterator = resource
  content { a = resource.value.b.id }
}
dynamic "resource" {
  content { a = resource.value.b.id }
}
b = [for resource in [] : resource.p.q]
c = resource.x_y["b"]
`), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	body := f.Body.(*hclsyntax.Body)
	shortenResourceReferences(body)
	short := 0
	_ = hclsyntax.VisitAll(body, func(n hclsyntax.Node) hcl.Diagnostics {
		if x, ok := n.(*hclsyntax.ScopeTraversalExpr); ok && x.Traversal.RootName() != "resource" {
			if key := referenceKey(x.Traversal); key != "x_y.b" {
				t.Error(key)
			}
			short++
		}
		return nil
	})
	if short != 1 {
		t.Fatal(short)
	}
}
