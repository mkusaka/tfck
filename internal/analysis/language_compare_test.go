package analysis

import (
	"path/filepath"
	"testing"
)

// The base and the head are compared without state, so all findings are
// warnings about what the next plan or a caller would meet.
func TestLanguageCompareBase(t *testing.T) {
	for _, tc := range []struct {
		name       string
		base, head map[string]string
		want       []string
	}{
		{"expansion", map[string]string{"main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\nresource \"terraform_data\" \"b\" {\n  count = 1\n}\nresource \"terraform_data\" \"c\" {\n  for_each = { k = 1 }\n}\nresource \"terraform_data\" \"d\" {\n  input = 1\n}\nresource \"terraform_data\" \"e\" {\n  count = 1\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"a\" {\n  count = 1\n}\nresource \"terraform_data\" \"b\" {\n  for_each = { k = 1 }\n}\nresource \"terraform_data\" \"c\" {\n  input = 1\n}\nresource \"terraform_data\" \"d\" {\n  for_each = {}\n}\nresource \"terraform_data\" \"e\" {\n  count = 2\n}\n"}, []string{
			"TFCK_UNMOVED 10 Instance keys changed since the base revision, so existing instances of terraform_data.d would be destroyed and created again -> Add moved blocks for the instances to keep [no expansion]",
			"TFCK_UNMOVED 4 Instance keys changed since the base revision, so existing instances of terraform_data.b would be destroyed and created again -> Add moved blocks for the instances to keep [count]",
			"TFCK_UNMOVED 7 Instance keys changed since the base revision, so existing instances of terraform_data.c would be destroyed and created again -> Add moved blocks for the instances to keep [for_each]",
		}},
		{"renamed", map[string]string{"main.tf": "resource \"terraform_data\" \"old\" {\n  input = \"a\"\n  triggers_replace = \"b\"\n}\nresource \"terraform_data\" \"lone\" {\n  input = \"zzz\"\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"new\" {\n  input = \"a\"\n  triggers_replace = \"b\"\n}\nresource \"terraform_data\" \"other\" {\n  triggers_replace = \"q\"\n}\n"}, []string{
			"TFCK_UNMOVED 1 terraform_data.old is gone since the base revision and terraform_data.new is new. Without a moved block the plan destroys the object and creates another -> moved { from = terraform_data.old, to = terraform_data.new }",
		}},
		{"most similar wins", map[string]string{"main.tf": "resource \"terraform_data\" \"old\" {\n  input = 1\n  triggers_replace = 2\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"a_half\" {\n  input = 1\n  triggers_replace = 3\n}\nresource \"terraform_data\" \"b_same\" {\n  input = 1\n  triggers_replace = 2\n}\n"}, []string{
			"TFCK_UNMOVED 5 terraform_data.old is gone since the base revision and terraform_data.b_same is new. Without a moved block the plan destroys the object and creates another -> moved { from = terraform_data.old, to = terraform_data.b_same }",
		}},
		{"one new object takes one old", map[string]string{"main.tf": "resource \"terraform_data\" \"x1\" {\n  input = 1\n}\nresource \"terraform_data\" \"x2\" {\n  input = 1\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"y\" {\n  input = 1\n}\n"}, []string{
			"TFCK_UNMOVED 1 terraform_data.x1 is gone since the base revision and terraform_data.y is new. Without a moved block the plan destroys the object and creates another -> moved { from = terraform_data.x1, to = terraform_data.y }",
		}},
		{"other type is not a rename", map[string]string{"main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\ndata \"terraform_remote_state\" \"s\" { backend = \"local\" }\n"}, map[string]string{"main.tf": "resource \"null_resource\" \"a\" {\n  input = 1\n}\n"}, nil},
		{"blocks compared", map[string]string{"main.tf": "resource \"terraform_data\" \"old\" {\n  provisioner \"local-exec\" {\n    command = \"a\"\n  }\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"new\" {\n  provisioner \"local-exec\" {\n      command =    \"a\"\n    }\n}\n"}, []string{
			"TFCK_UNMOVED 1 terraform_data.old is gone since the base revision and terraform_data.new is new. Without a moved block the plan destroys the object and creates another -> moved { from = terraform_data.old, to = terraform_data.new }",
		}},
		{"moved and removed handled", map[string]string{"main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\nresource \"terraform_data\" \"b\" {\n  input = 1\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"c\" {\n  input = 1\n}\nmoved {\n  from = terraform_data.a\n  to = terraform_data.c\n}\nremoved {\n  from = terraform_data.b\n  lifecycle { destroy = false }\n}\n"}, nil},
		{"moved into a module", map[string]string{"main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\n", "c/main.tf": ""}, map[string]string{"main.tf": "module \"m\" {\n  source = \"./c\"\n}\n", "c/main.tf": "resource \"terraform_data\" \"a\" {\n  input = 2\n}\n"}, []string{
			"c/main.tf TFCK_UNMOVED 1 terraform_data.a is gone since the base revision and module.m.terraform_data.a is new. Without a moved block the plan destroys the object and creates another -> moved { from = terraform_data.a, to = module.m.terraform_data.a }",
		}},
		{"module renamed", map[string]string{"main.tf": "module \"m\" {\n  source = \"./c\"\n}\n", "c/main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\n"}, map[string]string{"main.tf": "module \"n\" {\n  source = \"./c\"\n}\n", "c/main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\n"}, []string{
			"TFCK_UNMOVED 1 module.m is gone since the base revision and module.n is new. Without a moved block the plan destroys the object and creates another -> moved { from = module.m, to = module.n }",
		}},
		{"moved out of the base module", map[string]string{"main.tf": "module \"m\" {\n  source = \"./c\"\n}\n", "c/main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\n", "c/main.tf": ""}, []string{
			"TFCK_UNMOVED 1 module.m.terraform_data.a is gone since the base revision and terraform_data.a is new. Without a moved block the plan destroys the object and creates another -> moved { from = module.m.terraform_data.a, to = terraform_data.a }",
		}},
		{"installed module content unknown", map[string]string{"main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\n"}, map[string]string{"main.tf": "module \"m\" {\n  source = \"a/b/c\"\n}\n"}, nil},
		{"base module content unknown", map[string]string{"main.tf": "module \"m\" {\n  source = \"a/b/c\"\n}\n"}, map[string]string{"main.tf": "resource \"terraform_data\" \"a\" {\n  input = 1\n}\n"}, nil},
		{"interface", map[string]string{"main.tf": "variable \"req\" {\n  default = 1\n}\nvariable \"typ\" {\n  type = list(string)\n}\nvariable \"wide\" {\n  type = number\n}\nvariable \"dyn\" {\n  type = any\n}\nvariable \"obj\" {\n  type = object({ a = optional(string) })\n}\nvariable \"keep\" {\n}\nvariable \"gone1\" {\n}\nvariable \"gone2\" {\n}\noutput \"o1\" { value = 1 }\noutput \"o2\" { value = 1 }\noutput \"kept\" { value = 1 }\n"}, map[string]string{"main.tf": "variable \"req\" {\n}\nvariable \"typ\" {\n  type = string\n}\nvariable \"wide\" {\n  type = string\n}\nvariable \"dyn\" {\n  type = string\n}\nvariable \"obj\" {\n  type = object({ a = optional(string), b = optional(number) })\n}\nvariable \"keep\" {\n}\nvariable \"new\" {\n}\nvariable \"newdef\" {\n  default = 1\n}\noutput \"kept\" { value = 1 }\noutput \"new_output\" { value = 1 }\n"}, []string{
			"TFCK_INTERFACE 1 Removed outputs since the base revision, which breaks callers that use them: o1, o2",
			"TFCK_INTERFACE 1 Removed variables since the base revision, which breaks callers that use them: gone1, gone2",
			"TFCK_INTERFACE 1 var.req became required since the base revision, which breaks callers that omit it",
			"TFCK_INTERFACE 17 var.new is new since the base revision and has no default, which breaks existing callers",
			"TFCK_INTERFACE 4 The type of var.typ no longer accepts values of its type in the base revision [list(string)]",
			"TFCK_UNTYPED 1 var.req has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 15 var.keep has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 17 var.new has no type, so tfck and Terraform accept any value",
			"TFCK_UNTYPED 19 var.newdef has no type, so tfck and Terraform accept any value",
		}},
		{"many removed", map[string]string{"main.tf": "variable \"v01\" {\n  default = 1\n}\nvariable \"v02\" {\n  default = 1\n}\nvariable \"v03\" {\n  default = 1\n}\nvariable \"v04\" {\n  default = 1\n}\nvariable \"v05\" {\n  default = 1\n}\nvariable \"v06\" {\n  default = 1\n}\nvariable \"v07\" {\n  default = 1\n}\nvariable \"v08\" {\n  default = 1\n}\nvariable \"v09\" {\n  default = 1\n}\nvariable \"v010\" {\n  default = 1\n}\n"}, map[string]string{"main.tf": ""}, []string{
			"TFCK_INTERFACE 1 Removed variables since the base revision, which breaks callers that use them: v01, v010, v02, v03, v04, v05, v06, v07 and 2 more",
		}},
		{"root modules have no callers", map[string]string{"main.tf": "variable \"gone\" {\n}\nprovider \"terraform\" {}\n"}, map[string]string{"main.tf": "variable \"new\" {\n}\nprovider \"terraform\" {}\n"}, []string{
			"TFCK_UNTYPED 1 var.new has no type, so tfck and Terraform accept any value",
		}},
		{"backend makes a root", map[string]string{"main.tf": "variable \"gone\" {\n}\nterraform {\n  backend \"local\" {}\n}\n"}, map[string]string{"main.tf": "variable \"new\" {\n}\n"}, []string{
			"TFCK_UNTYPED 1 var.new has no type, so tfck and Terraform accept any value",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := languageTree(t, tc.head)
			r := check(t, Options{Root: root, Base: languageTree(t, tc.base)})
			languageCompare(t, r, tc.want)
			if r.Errors != 0 {
				t.Errorf("a comparison gives no errors: %+v", r.Diagnostics)
			}
		})
	}
	// Without a base directory there is nothing to compare with.
	root := languageTree(t, map[string]string{"main.tf": "variable \"a\" { type = string }\n"})
	if r := check(t, Options{Root: root, Base: filepath.Join(root, "missing")}); len(r.Diagnostics) != 0 {
		t.Error(r.Diagnostics)
	}
}
