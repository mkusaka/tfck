package analysis

import (
	"os"
	"path/filepath"
	"testing"
)

const fallbackChild = `variable "obj" {
  type = object({ name=optional(string), n=optional(number,7) })
  nullable = false
  default = {}
}
variable "val" {
  type = string
  default = "default"
}
output "a" { value=try(var.obj.name,"missing") }
output "n" { value=try(var.obj.n,0) }
output "b" { value=try(var.val,"missing") }
output "c" { value=can(var.obj.name) }
`

func childSnapshot(t *testing.T, src string) Options {
	t.Helper()
	opt := snapshot(t, src)
	if err := os.Mkdir(filepath.Join(opt.Root, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	opt.Files["child/main.tf"] = []byte(fallbackChild)
	opt.Strict = true
	return opt
}

func TestModuleOutputFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name, arguments, a, b           string
		nullDefault, override, optional bool
	}{
		{"omitted", "", "null", "non_null", false, false, false},
		{"explicit null", "obj=null\nval=null", "null", "null", true, true, false},
		{"empty object", "obj={}\nval=null", "null", "null", false, true, false},
		{"optional null", "obj={name=null,n=null}\nval=null", "null", "null", false, true, true},
		{"supplied", `obj={name="x",n=5}
val="x"`, "non_null", "non_null", false, false, false},
		{"symbolic", "obj=var.settings\nval=var.owner", "", "", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := childSnapshot(t, `variable "settings" { type=object({name=optional(string),n=optional(number)}) }
variable "owner" { type=string }
module "inner" {
 source="./child"
`+tc.arguments+`
}
locals {
 a=try(module.inner.a,"extra")
 b=try(module.inner.b,"extra")
 n=module.inner.n
 ok=can(module.inner.a)
}
`)
			report := check(t, opt)
			if report.Errors != 0 {
				t.Fatal(report.Diagnostics)
			}
			caller := map[string]int{}
			child := map[string]int{}
			for _, d := range report.Diagnostics {
				switch d.Range.File {
				case "main.tf":
					caller[d.Code]++
				case "child/main.tf":
					child[d.Code]++
				}
			}
			if caller["TFCK_TRY"] != 2 || caller["TFCK_CAN"] != 1 || child["TFCK_TRY"] != 3 || child["TFCK_CAN"] != 1 {
				t.Errorf("caller and child safety checks: %+v", report.Diagnostics)
			}
			if (caller["TFCK_NULL_DEFAULT"] > 0) != tc.nullDefault || (caller["TFCK_OVERRIDE_DEFAULT"] > 0) != tc.override || (caller["TFCK_OPTIONAL_DEFAULT"] > 0) != tc.optional {
				t.Errorf("caller location: %+v", report.Diagnostics)
			}
			if tc.a == "" {
				return
			}
			want := map[string]string{"local.a": tc.a, "local.b": tc.b, "local.n": "non_null", "local.ok": "non_null"}
			for _, node := range report.Nodes {
				if kind, ok := want[node.Address]; ok {
					if !node.Known || node.Nullability != kind {
						t.Errorf("%s: got known=%v, %s, want %s", node.Address, node.Known, node.Nullability, kind)
					}
					delete(want, node.Address)
				}
			}
			if len(want) > 0 {
				t.Errorf("missing output consumers: %v", want)
			}
		})
	}
}

func TestUnprovenModuleAccess(t *testing.T) {
	for _, tc := range []struct{ name, source, meta, access string }{
		{"unavailable", "./missing", "", "module.inner.a"},
		{"undeclared output", "./child", "", "module.inner.missing"},
		{"conditional instance", "./child", "count = var.enabled ? 1 : 0", "module.inner[0].a"},
		{"missing instance", "./child", "count = 0", "module.inner[0].a"},
		{"dynamic instance", "./child", "for_each = var.instances", `module.inner["item"].a`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := childSnapshot(t, `variable "enabled" { type=bool }
variable "instances" { type=map(string) }
module "inner" {
 source="`+tc.source+`"
 `+tc.meta+`
}
locals {
 a=try(`+tc.access+`,"missing")
 ok=can(`+tc.access+`)
}
`)
			r := check(t, opt)
			for _, d := range r.Diagnostics {
				if d.Range.File == "main.tf" && (d.Code == "TFCK_TRY" || d.Code == "TFCK_CAN" || d.Code == "TFCK_EVAL") {
					t.Errorf("unsafe module access classified as guaranteed: %+v", d)
				}
			}
		})
	}
}
