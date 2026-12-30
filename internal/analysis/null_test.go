package analysis

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInputContracts(t *testing.T) {
	for _, c := range []struct {
		title, body, inputs, kind string
		codes                     []string
		errors                    int
	}{
		{"required", "nullable = false", "", "maybe_null", []string{"TFCK_REQUIRED"}, 1},
		{"null default rejected", "nullable=false\n default=null", "", "null", []string{"TFCK_NULL"}, 1},
		{"nullable default", "default=9", "x=null", "null", []string{"TFCK_OVERRIDE_DEFAULT"}, 0},
		{"null substitution", "nullable=false\n default=9", "x=null", "non_null", []string{"TFCK_DEFAULT_NON_NULL", "TFCK_NULL_DEFAULT"}, 0},
		{"omission", "nullable=false\n default=9", "", "non_null", []string{"TFCK_DEFAULT_NON_NULL"}, 0},
		{"explicit value", "nullable=false\n default=9", "x=2", "non_null", []string{"TFCK_DEFAULT_NON_NULL"}, 0},
		{"nullable", "default=null", "", "null", nil, 0},
		{"explicit null rejected", "nullable=false", "x=null", "maybe_null", []string{"TFCK_NULL"}, 1},
	} {
		t.Run(c.title, func(t *testing.T) {
			opt := snapshot(t, "variable \"x\" {\n type=number\n "+c.body+"\n}")
			opt.Query = "var.x"
			opt.Concrete = true
			if c.inputs != "" {
				opt.Vars = []string{"in.tfvars"}
				if err := os.WriteFile(filepath.Join(opt.Root, opt.Vars[0]), []byte(c.inputs), 0600); err != nil {
					t.Fatal(err)
				}
			}
			r := check(t, opt)
			if r.Errors != c.errors || len(r.Diagnostics) != len(c.codes) || c.errors == 0 && r.Answer.Nullability != c.kind {
				t.Fatal(r.Diagnostics, r.Answer)
			}
			for _, code := range c.codes {
				found := false
				for _, d := range r.Diagnostics {
					if d.Code == code {
						found = true
					}
				}
				if !found {
					t.Fatal(code, r.Diagnostics)
				}
			}
		})
	}
}
func TestNullUse(t *testing.T) {
	for _, c := range []struct {
		expr string
		want bool
	}{
		{"length(var.x)", true},
		{"length(var.y)", false},
		{"var.x == null ? 0 : length(var.x)", false},
		{"try(length(var.x), 0)", false},
		{"length(coalesce(var.x, \"default\"))", false},
	} {
		o := snapshot(t, "variable \"x\" { type=string }\nvariable \"y\" {\n type=string\n nullable=false\n}\nlocals { size="+c.expr+" }")
		o.Strict = true
		r := check(t, o)
		found := false
		for _, d := range r.Diagnostics {
			if d.Code == "TFCK_NULL_USE" {
				found = true
			}
		}
		if found != c.want {
			t.Fatal(c, r)
		}
	}
}
func TestNestedDefaults(t *testing.T) {
	opt := snapshot(t, `variable "options" {
 type = object({nested=optional(object({label=optional(string)}),{})})
 nullable=false
}
locals {
 result=try(var.options.nested.label,"backup")
}`)
	r := check(t, opt)
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_TRY" {
			return
		}
	}
	t.Fatal(r)
}
func TestPrecedence(t *testing.T) {
	o := snapshot(t, `variable "n" {
 type = number
 default = 0
 validation {
 condition = var.n == 4
 error_message = "invalid"
 }
}`)
	for n, s := range map[string]string{"terraform.tfvars": "n=1", "terraform.tfvars.json": `{"n":2}`, "x.auto.tfvars": "n=3", "z.auto.tfvars.json": `{"n":4}`} {
		if err := os.WriteFile(filepath.Join(o.Root, n), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	o.Concrete = true
	if r := check(t, o); r.Errors != 0 {
		t.Fatal(r)
	}
	o.Vars = []string{"terraform.tfvars"}
	if r := check(t, o); r.Errors != 1 {
		t.Fatal(r)
	}
}
