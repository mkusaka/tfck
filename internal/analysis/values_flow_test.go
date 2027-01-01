package analysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const valuesFlowInputs = `variable "k" {
  type = string
  validation {
    condition     = contains(["a", "b"], var.k)
    error_message = "x"
  }
}
variable "free" { type = string }
variable "sec" {
  type      = map(string)
  sensitive = true
}
variable "um" { type = map(string) }
variable "any" { type = any }
`

// Each source has the findings listed, besides undecided conditions.
func TestValuesFlow(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"mapCover":         {"locals { m = { a = 1 } }\noutput \"v\" { value = local.m[var.k] }", "TFCK_KEY_COVERAGE possible \"b\""},
		"mapCoverTyped":    {"locals { m = tomap({ a = 1 }) }\noutput \"v\" { value = local.m[var.k] }", "TFCK_KEY_COVERAGE possible \"b\""},
		"mapCoverFull":     {"locals { m = tomap({ a = 1, b = 2 }) }\noutput \"v\" { value = local.m[var.k] }", ""},
		"coverUnknown":     {"output \"v\" { value = var.um[var.k] }", ""},
		"coverSens":        {"output \"v\" {\n  value = var.sec[var.k]\n  sensitive = true\n}", ""},
		"coverTuple":       {"output \"v\" { value = [1][var.k] }", ""},
		"coverAny":         {"output \"v\" { value = var.any[var.k] }", ""},
		"entry":            {"locals { m = { a = { x = 1 }, b = { y = 1 } } }\noutput \"v\" { value = local.m[var.free].x }", "TFCK_KEY_COVERAGE possible b"},
		"entryChoice":      {"locals { m = { a = { x = 1 }, b = { x = 1 }, c = { y = 1 } } }\noutput \"v\" { value = local.m[var.k].x }", ""},
		"entryKnownKey":    {"locals { m = { a = { x = 1 }, b = { y = 1 } } }\noutput \"v\" { value = local.m[\"a\"].x }", ""},
		"entryAll":         {"locals { m = { a = { x = 1 }, b = { x = 2 } } }\noutput \"v\" { value = local.m[var.free].x }", ""},
		"entryNone":        {"locals { m = { a = { z = 1 }, b = { z = 2 } } }\noutput \"v\" { value = local.m[var.free].x }", ""},
		"entryNested":      {"locals { m = { a = { x = { y = 1 } }, b = { x = {} } } }\noutput \"v\" { value = local.m[var.free].x.y }", "TFCK_KEY_COVERAGE possible b"},
		"entryNullMid":     {"locals { m = { a = { x = { y = 1 } }, b = { x = null } } }\noutput \"v\" { value = local.m[var.free].x.y }", ""},
		"entrySens":        {"locals { m = sensitive({ a = { x = 1 }, b = { y = 1 } }) }\noutput \"v\" {\n  value = local.m[var.free].x\n  sensitive = true\n}", ""},
		"entryMany":        {"locals { m = { a = { x = 1 }, b = { y = 1 }, c = { y = 1 }, d = { y = 1 }, e = { y = 1 }, f = { y = 1 }, g = { y = 1 }, h = { y = 1 }, i = { y = 1 }, j = { y = 1 }, k = { y = 1 } } }\noutput \"v\" { value = local.m[var.free].x }", "TFCK_KEY_COVERAGE possible b, c, d, e, f, g, h, i"},
		"lookup":           {"output \"v\" { value = lookup(var.any, var.free, {}).x }", "TFCK_KEY_COVERAGE possible "},
		"lookupCore":       {"output \"v\" { value = core::lookup(var.any, var.free, { y = 1 }).x }", "TFCK_KEY_COVERAGE possible "},
		"lookupHas":        {"output \"v\" { value = lookup(var.any, var.free, { x = 1 }).x }", ""},
		"lookupKnownKey":   {"output \"v\" { value = lookup(var.any, \"k\", {}).x }", ""},
		"lookupTwo":        {"output \"v\" { value = lookup(var.any, var.free).x }", ""},
		"lookupUnknownDef": {"output \"v\" { value = lookup(var.any, var.free, var.any).x }", ""},
		"format":           {"output \"v\" { value = format(\"%s-%s\", var.free) }", "TFCK_EXPRESSION definite 1 values"},
		"formatlist":       {"output \"v\" { value = core::formatlist(\"%s\", var.free, var.free) }", "TFCK_EXPRESSION definite 2 values"},
		"formatOk":         {"output \"v\" { value = format(\"%s\", var.free) }", ""},
		"formatUnknownFmt": {"output \"v\" { value = format(var.free, var.free) }", ""},
		"formatNum":        {"output \"v\" { value = format(1, var.free) }", ""},
		"formatSens":       {"output \"v\" {\n value = format(sensitive(\"%s%s\"), var.free)\n sensitive = true\n}", ""},
		"formatExpand":     {"output \"v\" { value = format(\"%s%s\", var.any...) }", ""},
		"replaceBad":       {"output \"v\" { value = replace(var.free, \"/(/\", \"\") }", "TFCK_EXPRESSION definite "},
		"replaceOk":        {"output \"v\" { value = replace(var.free, \"/a+/\", \"\") }", ""},
		"replaceLiteral":   {"output \"v\" { value = replace(var.free, \"(\", \"\") }", ""},
		"replaceSlash":     {"output \"v\" { value = replace(var.free, \"/\", \"\") }", ""},
		"replacePrefix":    {"output \"v\" { value = replace(var.free, \"/(\", \"\") }", ""},
		"replaceSuffix":    {"output \"v\" { value = replace(var.free, \"(/\", \"\") }", ""},
		"replaceShort":     {"output \"v\" { value = replace(var.free, \"\", \"\") }", ""},
		"replaceEmpty":     {"output \"v\" { value = replace(var.free, \"//\", \"\") }", ""},
		"aliasCmp":         {"variable \"l\" { type = list(string) }\nlocals {\n a = var.l\n b = local.a\n}\noutput \"v\" { value = local.b == [] }", "TFCK_COMPARE definite tuple"},
		"loopCmp":          {"variable \"l\" { type = list(object({ a = list(string) })) }\noutput \"v\" { value = [for x in var.l : x.a == []] }", "TFCK_COMPARE definite tuple"},
		"loopValues":       {"variable \"l\" { type = map(map(list(string))) }\noutput \"v\" { value = [for x in values(var.l) : [for y in tomap(x) : y == []]] }", "TFCK_COMPARE definite tuple"},
		"loopLocal":        {"variable \"l\" { type = list(list(string)) }\nlocals { c = toset(var.l) }\noutput \"v\" { value = [for x in local.c : x == []] }", "TFCK_COMPARE definite tuple"},
		"loopFor":          {"variable \"l\" { type = list(list(string)) }\noutput \"v\" { value = [for x in [for y in var.l : y] : x == []] }", "TFCK_COMPARE definite tuple"},
		"loopGroup":        {"variable \"l\" { type = list(string) }\noutput \"v\" { value = [for x in { for y in var.l : y => y... } : x == \"\"] }", ""},
		"loopKey":          {"variable \"l\" { type = list(string) }\noutput \"v\" { value = [for k, x in var.l : k == []] }", ""},
		"loopSplit":        {"variable \"l\" { type = list(string) }\noutput \"v\" { value = [for x in split(\",\", var.l[0]) : x == []] }", ""},
		"each":             {"variable \"s\" { type = set(object({ a = list(string) })) }\nresource \"terraform_data\" \"x\" {\n for_each = { for v in var.s : \"k\" => v... }\n input = each.value == []\n}", ""},
		"each2":            {"variable \"s\" { type = map(object({ a = list(string) })) }\nresource \"terraform_data\" \"x\" {\n for_each = var.s\n input = [each.value.a == [], each.key == []]\n}", "TFCK_COMPARE possible tuple"},
		"ownValidation":    {"variable \"c\" {\n  type = string\n  validation {\n    condition     = var.c == \"z\" || contains([\"a\"], var.c)\n    error_message = \"x\"\n  }\n}", ""},
		"otherValidation":  {"variable \"c\" {\n  type = string\n  validation {\n    condition     = var.k == \"z\" || var.c == \"a\"\n    error_message = \"x\"\n  }\n}", "TFCK_COMPARE definite \"z\""},
		"manyChoices":      {"variable \"c\" {\n  type = string\n  validation {\n    condition     = contains([\"c1\",\"c2\",\"c3\",\"c4\",\"c5\",\"c6\",\"c7\",\"c8\",\"c9\"], var.c)\n    error_message = \"x\"\n  }\n}\noutput \"v\" { value = var.c == \"c10\" }", "TFCK_COMPARE definite \"c10\""},
		"nestedList":       {"variable \"l\" { type = list(object({ a = optional(object({ b = optional(string) }), {}) , c = optional(object({ d = optional(string) })) })) }\noutput \"v\" { value = [for x in var.l : x.a.b] }\noutput \"w\" { value = [for x in var.l : \"${x.a.b}\"] }\noutput \"u\" { value = [for x in var.l : x.c.d] }", "TFCK_OPTIONAL_USE possible null when omitted"},
		"mapEach":          {"variable \"m\" { type = map(object({ a = optional(object({ b = string })) })) }\nresource \"terraform_data\" \"x\" {\n  for_each = var.m\n  input = each.value.a.b\n}", "TFCK_OPTIONAL_USE possible null when omitted"},
		"countBlock":       {"variable \"o\" { type = object({ a = optional(object({ b = string })) }) }\nresource \"terraform_data\" \"x\" {\n  count = var.free == \"\" ? 0 : 1\n  input = var.o.a.b\n}", ""},
		"forEachBlock":     {"variable \"o\" { type = object({ a = optional(object({ b = string })) }) }\nresource \"terraform_data\" \"x\" {\n  for_each = toset([var.free])\n  input = var.o.a.b\n}", ""},
		"plainBlock":       {"variable \"o\" { type = object({ a = optional(object({ b = string })) }) }\nresource \"terraform_data\" \"x\" {\n  input = var.o.a.b\n}", "TFCK_OPTIONAL_USE possible null when omitted"},
		"validated":        {"variable \"o\" {\n  type = object({ a = optional(string) })\n  validation {\n    condition = var.o.a != null\n    error_message = \"x\"\n  }\n}\noutput \"v\" { value = upper(var.o.a) }", ""},
		"validatedByName":  {"variable \"o\" {\n  type = list(object({ a = optional(string) }))\n  validation {\n    condition = alltrue([for i in var.o : i.a != null])\n    error_message = \"x\"\n  }\n}\noutput \"v\" { value = [for i in var.o : upper(i.a)] }", ""},
		"validatedOther":   {"variable \"o\" {\n  type = object({ zz = optional(string), other = optional(string) })\n  validation {\n    condition = var.o.other != null\n    error_message = \"x\"\n  }\n}\noutput \"v\" { value = upper(var.o.zz) }", "TFCK_OPTIONAL_USE possible null when omitted"},
		"defaulted":        {"variable \"o\" { type = object({ a = optional(string, \"d\"), n = optional(string, null) }) }\noutput \"v\" { value = [upper(var.o.a), upper(var.o.n)] }", "TFCK_OPTIONAL_USE possible null when omitted"},
		"assigned":         {"variable \"o\" {\n type = object({ a = optional(string) })\n default = { a = \"x\" }\n}\noutput \"v\" { value = upper(var.o.a) }", "TFCK_OPTIONAL_USE possible null when omitted"},
		"defaultBad":       {"variable \"d\" {\n  type = string\n  default = \"z\"\n  validation {\n    condition = var.d == \"a\"\n    error_message = \"x\"\n  }\n}", "TFCK_DEFAULT_INVALID definite "},
		"defaultOk":        {"variable \"d\" {\n  type = string\n  default = \"a\"\n  validation {\n    condition = var.d == \"a\"\n    error_message = \"x\"\n  }\n}", ""},
		"defaultErr":       {"variable \"d\" {\n  type = object({ a = optional(string) })\n  default = {}\n  validation {\n    condition = length(var.d.a) > 0\n    error_message = \"x\"\n  }\n}", "TFCK_DEFAULT_INVALID definite "},
		"defaultErrOther":  {"variable \"d\" {\n  type = object({ a = optional(string) })\n  default = {}\n  validation {\n    condition = length(var.d.a) > 0 && var.free == \"\"\n    error_message = \"x\"\n  }\n}", ""},
		"defaultNull":      {"variable \"d\" {\n  type = string\n  default = null\n  validation {\n    condition = var.d == null ? true : length(var.d) > 0\n    error_message = \"x\"\n  }\n}", ""},
		"defaultUnknown":   {"variable \"d\" {\n  type = string\n  default = \"a\"\n  validation {\n    condition = var.d == var.free\n    error_message = \"x\"\n  }\n}", ""},
		"defaultSensitive": {"variable \"d\" {\n  type = string\n  default = \"a\"\n  sensitive = true\n  validation {\n    condition = var.d == \"b\"\n    error_message = \"x\"\n  }\n}", ""},
	} {
		got, expected := []string{}, ""
		for _, d := range check(t, snapshot(t, valuesFlowInputs+tc.src)).Diagnostics {
			if d.Code == "TFCK_CONDITION" {
				continue
			}
			got = append(got, d.Code+" "+d.Certainty+" "+d.Actual)
			expected = d.Expected
		}
		if strings.Join(got, "; ") != tc.want {
			t.Errorf("%s = %q, want %q", name, strings.Join(got, "; "), tc.want)
		}
		if name == "manyChoices" && expected != `"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8"` {
			t.Errorf("%s: expected %s", name, expected)
		}
	}
}

const valuesOptional = `
variable "v" {
  type = object({
    s    = optional(string)
    n    = optional(number)
    b    = optional(bool)
    l    = optional(list(string))
    m    = optional(map(string))
    o    = optional(object({ a = optional(string) }))
    keep = string
  })
}
variable "items" {
  type = list(object({ o = optional(object({ a = string })) }))
}
output "v" { value = %s }
`

// An omitted optional attribute is null, so only an expression that fails on
// null, and is always evaluated, is a finding.
func TestValuesOptionalUse(t *testing.T) {
	for expr, want := range map[string]int{
		"var.v.o.a":                                   1,
		"var.v.s":                                     0,
		`"${var.v.s}-x"`:                              1,
		`{ a = 1 }[var.v.s]`:                          1,
		"var.v.m[var.v.keep]":                         1,
		"-var.v.n":                                    1,
		"!var.v.b":                                    1,
		"var.v.b ? 1 : 2":                             1,
		"var.v.n > 1":                                 1,
		"1 + var.v.n":                                 1,
		"var.v.b && true":                             1,
		"var.v.b || true":                             1,
		"true && var.v.b":                             0,
		"var.v.n == null":                             0,
		`join(",", var.v.l)`:                          1,
		"core::length(var.v.l)":                       1,
		`lookup(var.v.m, "k", "d")`:                   1,
		"coalesce(var.v.s, var.v.keep)":               0,
		"[for x in var.v.l : x]":                      1,
		"can(var.v.o.a)":                              0,
		`try(var.v.o.a, "")`:                          0,
		"core::can(var.v.o.a)":                        0,
		"var.v.keep == \"\" || var.v.o.a == \"\"":     0,
		"var.v.o != null && var.v.o.a == \"\"":        0,
		"var.v.o == null ? \"\" : var.v.o.a":          0,
		"[for x in var.items : x.o.a if x.o != null]": 0,
		"[for x in var.items : x.o.a]":                1,
		// A finished guard or loop must not affect what follows it.
		"[var.v.keep == \"\" ? 1 : 2, var.v.o.a]":                  1,
		"[can(1), var.v.o.a]":                                      1,
		"[[for x in [1] : x], [for x in var.items : x.o.a]]":       1,
		"[[for x in var.items : 1], [for y in var.items : y.o.a]]": 1,
		"[for x in var.items : [for y in [1] : y]][var.v.n]":       1,
		"[for x in var.items : [for y in var.items : y.o.a]]":      1,
	} {
		got := 0
		for _, code := range valuesCodes(check(t, snapshot(t, fmt.Sprintf(valuesOptional, expr)))) {
			if code == "TFCK_OPTIONAL_USE" {
				got++
			}
		}
		if got != want {
			t.Errorf("%s: %d findings, want %d", expr, got, want)
		}
	}
}

// Terraform does not convert the operands of == and !=.
func TestValuesComparisons(t *testing.T) {
	for expr, want := range map[string]string{
		"var.list == []":            "tuple|length(var.list) == 0",
		"var.list != []":            "tuple|length(var.list) > 0",
		"var.nested[0] == []":       "tuple|",
		"var.map == {}":             "object|length(var.map) == 0",
		"var.full == {}":            "object|",
		"var.none == {}":            "",
		"var.full == { a = 1 }":     "",
		"var.list == 1":             "number|",
		"var.choice == \"z\"":       "\"z\"|a",
		"\"z\" == var.choice":       "\"z\"|a",
		"var.choice != \"a\"":       "",
		"var.list == var.nested[0]": "",
	} {
		r := check(t, snapshot(t, fmt.Sprintf(`
variable "list" { type = list(string) }
variable "nested" { type = list(list(string)) }
variable "map" { type = map(string) }
variable "full" { type = object({ a = number }) }
variable "none" { type = object({}) }
variable "choice" {
  type = string
  validation {
    condition     = contains(["a", "b"], var.choice)
    error_message = "x"
  }
}
output "v" { value = %s }
`, expr)))
		got := ""
		if i := slices.IndexFunc(r.Diagnostics, func(d Diagnostic) bool { return d.Code == "TFCK_COMPARE" }); i >= 0 {
			got = r.Diagnostics[i].Actual + "|" + r.Diagnostics[i].Suggestion
		}
		if got != want {
			t.Errorf("%s = %q, want %q (%v)", expr, got, want, valuesCodes(r))
		}
	}
}
