package analysis

import (
	"fmt"
	"strings"
	"testing"
)

const nullUseInputs = `variable "l" { type = list(string) }
variable "l2" { type = list(string) }
variable "s" { type = string }
variable "n" { type = number }
variable "b" { type = bool }
variable "o" { type = object({ a = object({ b = string }) }) }
variable "m" { type = map(string) }
variable "set" {
  type     = list(string)
  nullable = false
}
locals {
  l = var.l
  a = %s
}
`

// Every operand that Terraform rejects when it is null is reported, once per
// operand, and only as a possibility. The standard profile reports only those
// that a caller can reach with an explicit null.
func TestNullOperands(t *testing.T) {
	for _, tc := range []struct {
		expr string
		want []string // the reported operands
	}{
		{"length(var.l)", []string{"var.l"}},
		{"(length(var.l))", []string{"var.l"}},
		{"core::length(var.l)", []string{"var.l"}},
		{"length(var.set)", nil},
		{"tolist(var.l)", nil},
		{"join(\",\", var.l)", []string{"var.l"}},
		{"join(var.s, var.l)", []string{"var.s", "var.l"}},
		{"concat(var.l, var.l2)", []string{"var.l"}},
		{"length(var.l...)", nil},
		{"timestamp()", nil},
		{"[for v in var.l : v]", []string{"var.l"}},
		{"var.l[0]", []string{"var.l"}},
		{"var.set[var.n]", []string{"var.n"}},
		{"var.b ? 1 : 0", []string{"var.b"}},
		{"var.n + 1", []string{"var.n"}},
		{"1 + var.n", []string{"var.n"}},
		{"var.b && true", []string{"var.b"}},
		{"true && var.b", nil},
		{"false || var.b", nil},
		{"var.n == 1", nil},
		{"var.o.a", []string{"var.o"}}, // the object itself can be null
		{"var.o", nil},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			opt := snapshot(t, fmt.Sprintf(nullUseInputs, tc.expr))
			opt.Strict = true
			line := strings.Split(string(opt.Files["main.tf"]), "\n")[13]
			var got []string
			for _, d := range check(t, opt).Diagnostics {
				if d.Code != "TFCK_NULL_USE" || d.Range.Line != 14 {
					continue
				}
				got = append(got, line[d.Range.Column-1:d.Range.EndColumn-1])
				if d.Certainty != "possible" {
					t.Errorf("certainty: %+v", d)
				}
			}
			want := strings.Join(tc.want, " ")
			if strings.Join(got, " ") != want {
				t.Errorf("strict: got %q, want %q", got, want)
			}
			opt.Concrete = true
			if s := found(t, opt, "TFCK_NULL_USE"); s != "" {
				t.Error("a run with inputs has no possible null:", s)
			}
			opt.Concrete, opt.Strict = false, false
			standard := found(t, opt, "TFCK_NULL_USE") != ""
			if reachable := len(tc.want) > 0 && strings.HasPrefix(tc.want[0], "var."); standard && !reachable {
				t.Error("standard profile reports", tc.expr)
			}
		})
	}
}

// A validation that compares a non-null input with null is either redundant or
// impossible. A caller of a module, or a value file, decides nothing about it.
func TestNullValidations(t *testing.T) {
	const input = `variable "x" {
  type     = string
  %s
  validation {
    condition     = %s
    error_message = "m"
  }
}
`
	for _, tc := range []struct{ nullable, condition, want string }{
		{"nullable = false", "var.x != null", "TFCK_NULL_VALIDATION 5"},
		{"nullable = false", "null != var.x", "TFCK_NULL_VALIDATION 5"},
		{"nullable = false", "var.x == null", "TFCK_NULL_CONFLICT 5"},
		{"nullable = false", "null == var.x", "TFCK_NULL_CONFLICT 5"},
		{"nullable = false", "var.x != \"\"", ""},
		{"nullable = false", "var.x == var.x", ""},
		{"nullable = false", "null == null && var.x != \"\"", ""},
		{"nullable = true", "var.x != null", ""},
		{"nullable = true", "var.x == null", ""},
	} {
		opt := snapshot(t, fmt.Sprintf(input, tc.nullable, tc.condition))
		if got := found(t, opt, "TFCK_NULL_VALIDATION", "TFCK_NULL_CONFLICT"); got != tc.want {
			t.Errorf("%s, %s: got %q, want %q", tc.nullable, tc.condition, got, tc.want)
		}
	}
	// Outside a validation the comparison only tests the value.
	for _, src := range []string{
		"variable \"x\" {\n nullable = false\n}\nlocals { a = var.x != null }",
		"variable \"x\" {\n nullable = false\n}\nresource \"terraform_data\" \"a\" {\n lifecycle {\n  precondition {\n   condition = var.x != null\n   error_message = \"m\"\n  }\n }\n}",
	} {
		if got := found(t, snapshot(t, src), "TFCK_NULL_VALIDATION", "TFCK_NULL_CONFLICT"); got != "" {
			t.Error(src, got)
		}
	}
	// A module validates an argument that its caller can still change.
	child := fmt.Sprintf(input, "nullable = false", "var.x != null")
	opt := withFiles(t, snapshot(t, "module \"c\" {\n source = \"./c\"\n x = \"a\"\n}"), map[string]string{"c/main.tf": child})
	if got := found(t, opt, "TFCK_NULL_VALIDATION"); got != "" {
		t.Error("inside a call:", got)
	}
}

// count and for_each must not be null. Only a nullable input can be.
func TestNullMeta(t *testing.T) {
	for _, tc := range []struct{ input, meta, want string }{
		{"type = number", "count = var.x", "TFCK_NULL_META 3"},
		{"type = map(string)", "for_each = var.x", "TFCK_NULL_META 3"},
		{"type = number\n default = 1", "count = var.x", "TFCK_NULL_META 6"},
		{"type = number\n nullable = false\n default = 1", "count = var.x", ""},
		{"type = number", "count = var.x == null ? 0 : var.x", ""},
	} {
		src := "variable \"x\" {\n " + tc.input + "\n}\nresource \"terraform_data\" \"a\" {\n " + tc.meta + "\n}"
		// The resource attribute is on the line after its header.
		line := strings.Count(src[:strings.Index(src, tc.meta)], "\n") + 1
		want := tc.want
		if want != "" {
			want = fmt.Sprintf("TFCK_NULL_META %d", line)
		}
		opt := snapshot(t, src)
		if got := found(t, opt, "TFCK_NULL_META"); got != "" {
			t.Error("standard profile:", tc, got)
		}
		opt.Strict = true
		for _, d := range check(t, opt).Diagnostics {
			if d.Code == "TFCK_NULL_META" && d.Certainty != "possible" {
				t.Error("certainty:", d)
			}
		}
		if got := found(t, opt, "TFCK_NULL_META"); got != want {
			t.Errorf("%v: got %q, want %q", tc, got, want)
		}
	}
}

// Only a written null that selects a default is reported.
func TestOptionalDefaultNulls(t *testing.T) {
	const input = `variable "x" {
  type = object({
    a = optional(string, "d")
    b = optional(string)
    n = optional(object({ c = optional(string, "d") }))
  })
  default = %s
}
variable "other" {
  type    = string
  default = null
}
`
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"{ a = null }", 1},
		{"{ a = null, n = { c = null } }", 2},
		{"{ b = null }", 0},
		{"{ a = \"v\" }", 0},
		{"{ n = null }", 0},
		{"null", 0},
	} {
		opt := snapshot(t, fmt.Sprintf(input, tc.value))
		if got := found(t, opt, "TFCK_OPTIONAL_DEFAULT"); got != "" {
			t.Error("standard profile:", tc.value, got)
		}
		opt.Strict = true
		want := strings.TrimSuffix(strings.Repeat("TFCK_OPTIONAL_DEFAULT 7, ", tc.want), ", ")
		if got := found(t, opt, "TFCK_OPTIONAL_DEFAULT"); got != want {
			t.Errorf("%s: got %q, want %q", tc.value, got, want)
		}
	}
	// A module argument that is not written out gives no location to blame.
	child := "variable \"x\" {\n type = object({ a = optional(string, \"d\") })\n}"
	for argument, want := range map[string]string{
		"{ a = null }":  "TFCK_OPTIONAL_DEFAULT 8",
		"{ a = var.y }": "", "{ (var.y) = null }": "", "{ for k, v in {} : k => v }": "", "var.z": "",
	} {
		root := "variable \"y\" { type = string }\nvariable \"z\" {\n type = map(string)\n}\n\nmodule \"c\" {\n source = \"./c\"\n x = " + argument + "\n}"
		opt := withFiles(t, snapshot(t, root), map[string]string{"c/main.tf": child})
		opt.Strict = true
		if got := found(t, opt, "TFCK_OPTIONAL_DEFAULT"); got != want {
			t.Errorf("%s: got %q, want %q", argument, got, want)
		}
	}
}
