package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func TestPrimitiveCoercions(t *testing.T) {
	const src = `variable "s" { type = string }
variable "n" { type = number }
variable "flag" { type = bool }
variable "dynamic" {}
resource "sample" "converted" {
  count   = "1"
  number  = "2"
  boolean = var.s
  text    = var.n
}
resource "sample" "explicit" {
  number  = tonumber("2")
  boolean = tobool("true")
  text    = "${var.n}"
}
resource "sample" "unknown" {
  number  = var.dynamic
  boolean = null
  text    = tostring(var.n)
}
module "child" {
  source = "./child"
  number = var.s
}
locals {
  mixed = var.flag ? 123 : "x"
  implicit = var.flag ? var.n : "prefix ${var.n}"
  same = var.flag ? tostring(123) : "x"
  null_arm = var.flag ? null : "x"
  loose_arm = var.flag ? var.dynamic : 1
  resource_arm = var.flag ? sample.explicit.number : "x"
  typed_null_arm = var.flag ? tostring(null) : 1
}
resource "sample" "reverse" {
  text = var.flag
}
`
	opt := childSnapshot(t, src)
	opt.Files["child/main.tf"] = []byte(`variable "number" { type = number }`)
	path := filepath.Join(opt.Root, "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/sample":{"resource_schemas":{"sample":{"block":{"attributes":{"number":{"type":"number","optional":true},"boolean":{"type":"bool","optional":true},"text":{"type":"string","optional":true}}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	opt.Provider, err = provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, strict := range []bool{false, true} {
		opt.Strict = strict
		want := map[int]string{6: "string/number", 7: "string/number"}
		if strict {
			want = map[int]string{6: "string/number", 7: "string/number", 8: "string/bool", 9: "number/string", 23: "string/number", 26: "number/string", 27: "number/string", 31: "number/string", 35: "bool/string"}
		}
		severity := map[bool]string{false: "info", true: "warning"}[strict]
		r := check(t, opt)
		if r.Errors != 0 {
			t.Fatalf("unexpected errors: %+v", r.Diagnostics)
		}
		for _, d := range r.Diagnostics {
			if d.Code != "TFCK_COERCE" {
				continue
			}
			if d.Range.File != "main.tf" || d.Severity != severity || d.Actual+"/"+d.Expected != want[d.Range.Line] {
				t.Errorf("unexpected conversion: %+v", d)
			}
			delete(want, d.Range.Line)
		}
		if len(want) != 0 {
			t.Errorf("missing conversions: %v", want)
		}
	}
}

func TestLiteralKeysInUnknownInstances(t *testing.T) {
	opt := childSnapshot(t, `variable "instances" { type = map(string) }
module "child" {
  source = "./child"
  for_each = var.instances
  settings = { nmae = "example", name = "a", name = "b" }
}`)
	opt.Files["child/main.tf"] = []byte(`variable "settings" { type = object({ name = string }) }`)
	for _, strict := range []bool{false, true} {
		opt.Strict = strict
		r := check(t, opt)
		severity, errors := "warning", 0
		if strict {
			severity, errors = "error", 2
		}
		seen := map[string]bool{}
		for _, d := range r.Diagnostics {
			if d.Code == "TFCK_EXTRA" || d.Code == "TFCK_DUPLICATE_KEY" {
				seen[d.Code] = true
				if d.Severity != severity || d.Certainty != "possible" {
					t.Errorf("unexpected finding in an instance of unknown count: %+v", d)
				}
			}
		}
		if len(seen) != 2 || r.Errors != errors {
			t.Errorf("strict=%t: %+v", strict, r.Diagnostics)
		}
	}
}

func TestLiteralKeyProfiles(t *testing.T) {
	const src = `variable "options" {
  type = object({ name = optional(string), nested = list(object({ name = optional(string) })) })
  default = {
    nmae = "outer"
    nested = [{ nmae = "inner", name = "valid" }]
  }
}
locals { duplicate = { name = "a", name = "b" } }
variable "unconstrained" {
  type    = any
  default = { arbitrary = true }
}
`
	opt := snapshot(t, src)
	lines := strings.Split(src, "\n")
	for _, strict := range []bool{false, true} {
		opt.Strict = strict
		level, errors := "warning", 0
		if strict {
			level, errors = "error", 3
		}
		r := check(t, opt)
		if r.Errors != errors || len(r.Diagnostics) != 3 {
			t.Fatalf("strict=%t: %+v", strict, r.Diagnostics)
		}
		for _, d := range r.Diagnostics {
			if d.Severity != level {
				t.Errorf("unexpected severity: %+v", d)
			}
			switch d.Range.Line {
			case 4, 5:
				key := lines[d.Range.Line-1][d.Range.Column-1 : d.Range.EndColumn-1]
				if d.Code != "TFCK_EXTRA" || key != "nmae" || !strings.Contains(d.Message, key) || d.Suggestion != "name" {
					t.Errorf("unexpected extra key: %+v", d)
				}
			case 8:
				if d.Code != "TFCK_DUPLICATE_KEY" || d.Range.Column != strings.LastIndex(lines[7], "name")+1 {
					t.Errorf("unexpected duplicate key: %+v", d)
				}
			default:
				t.Errorf("unexpected diagnostic: %+v", d)
			}
		}
	}
}

func TestNumbersThatLoseDigits(t *testing.T) {
	for source, want := range map[string]string{
		`variable "version" {
  type    = string
  default = 1.10
}`: "1.10",
		`variable "offset" {
  type    = string
  default = -1.10
}`: "-1.10",
		`variable "negative" {
  type    = string
  default = -1.1
}`: "",
		`variable "version" {
  type    = string
  default = 1.12
}`: "",
		`variable "size" {
  type    = number
  default = 1.10
}`: "",
		`variable "account" {
  type    = string
  default = 012345678901
}`: "012345678901",
	} {
		got := ""
		for _, d := range check(t, snapshot(t, source)).Diagnostics {
			if d.Code == "TFCK_COERCE" {
				got = strings.Trim(d.Expected, "\"")
			}
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", source, got, want)
		}
	}
}
