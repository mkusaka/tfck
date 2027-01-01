package lsp

import (
	"fmt"
	"strings"
	"testing"
)

var typeFixture = map[string]string{
	"main.tf": `variable "m" {
  type = map(object({
    a = optional(number, 1)
    b = optional(string)
    c = bool
  }))
}
variable "o" {
  type = object({ n = object({ k = optional(bool) }) })
}
variable "u" { default = null }
variable "z" {
  type = string
  default = null
}
variable "bad" {
  type    = number
  default = "x"
}
variable "dyn" {
  nullable = var.z
  default  = 1
}
variable "nn" {
  type     = number
  nullable = false
  default  = 1
}
variable "nnr" {
  type     = number
  nullable = false
}
locals {
  set   = toset([1, 2])
  obj   = { p = 1, q = 2 }
  mixed = { p = 1, q = "2" }
  lst   = [for x in var.o.n : x]
  ul    = [for i, x in var.nums : i + x]
  um    = { for k, x in var.bym : k => x... }
  us    = [for k, x in var.st : k]
  ulk   = { for i, x in var.nums : x => i }
  bad   = [for x in var.nums : x.nothing]
  scal  = [for x in var.z : x]
  cyc   = local.cyc
  sec   = { visible = sensitive(1) }
  short = var
  err   = 1 + "a"
  one_é2-x_ = 1
}
variable "nums" { type = list(number) }
variable "bym" { type = map(string) }
variable "st" { type = set(string) }
variable "lm" {
  type = list(string)
  default = ["a"]
}
resource "t" "m" {
  for_each = var.m
  v        = each.value.a
}
resource "t" "o" {
  for_each = local.obj
  v        = each.value
}
resource "t" "x" {
  for_each = local.mixed
  v        = each.value
}
resource "t" "s" {
  for_each = local.set
  v        = each.value
}
resource "t" "l" {
  for_each = var.lm
  count    = 1
  v        = count.index
}
`,
	"main_override.tf": `variable "lm" {
  type = set(number)
}
resource "t" "s" {
  for_each = { a = true }
}
locals {
  obj = { p = "s" }
}
`,
}

// Types, variable contracts, member completion and hover over one module with
// an override file.
func TestTypesAndContracts(t *testing.T) {
	snap := newSnapshot().With(map[string]any{"main.tf": newDocument(typeFixture["main.tf"]), "main_override.tf": newDocument(typeFixture["main_override.tf"])})
	m, err := loadModule(t.Context(), snap, []string{"main.tf", "main_override.tf"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, typ, contract string }{
		{"var.m", "map of object", "nullable, required input"},
		{"var.m.k.a", "number", "optional, non-null when the parent exists, missing or null uses the default"},
		{"var.m.k.b", "string", "optional, nullable, missing becomes null"},
		{"var.m.k.c", "bool", "required attribute, nullable"},
		{"var.m.k.zz", "dynamic", ""},
		{"var.o.n", "object", "required attribute, nullable"},
		{"var.o.n.k", "bool", "optional, nullable, missing becomes null"},
		{"var.o.zz.k", "dynamic", ""},
		{"var.o.n.k.q", "dynamic", ""},
		{"var.u", "dynamic", "nullable, null default"},
		{"var.z", "string", "nullable, null default"},
		{"var.bad", "number", "nullable, explicit null overrides the default"},
		{"var.dyn", "number", "nullable, explicit null overrides the default"},
		{"var.nn", "number", "non-null (nullable = false), explicit null uses the default"},
		{"var.nnr", "number", "non-null (nullable = false), required input"},
		{"var.nope", "dynamic", ""},
		{"var", "dynamic", ""},
		{"local.set", "set of number", ""},
		{"local.obj", "object", ""},
		{"local.obj.p", "string", ""},
		{"local.mixed", "object", ""},
		{"local.lst", "dynamic", ""},
		{"local.ul", "list of number", ""},
		{"local.um", "map of list of string", ""},
		{"local.us", "list of string", ""},
		{"local.ulk", "map of number", ""},
		{"local.bad", "dynamic", ""},
		{"local.scal", "dynamic", ""},
		{"local.cyc", "dynamic", ""},
		{"local.sec", "dynamic", ""},
		{"local.err", "dynamic", ""},
		{"var.lm", "set of number", "nullable, explicit null overrides the default"},
	} {
		if typ, contract := m.describe(m.files["main.tf"], 0, tc.path).FriendlyName(), m.metadata(tc.path); typ != tc.typ || contract != tc.contract {
			t.Errorf("%s: %q %q", tc.path, typ, contract)
		}
	}
	// Labels follow the typed text. Of all the names at the start only some are listed.
	for _, tc := range []struct{ typed, want string }{
		{"var.|", "bad (nullable, explicit null overrides the default); bym (nullable, required input); dyn (nullable, explicit null overrides the default); lm (nullable, explicit null overrides the default); m (nullable, required input); nn (non-null (nullable = false), explicit null uses the default); nnr (non-null (nullable = false), required input); nums (nullable, required input); o (nullable, required input); st (nullable, required input); u (nullable, null default); z (nullable, null default)"},
		{"var.m.|", ""},
		{"var.o.|", "n (required attribute, nullable)"},
		{"var.o.n.|", "k (optional, nullable, missing becomes null)"},
		{"local.|", "bad; cyc; err; lst; mixed; obj; one_é2-x_; scal; sec; set; short; ul; ulk; um; us"},
		{"l|", "length; local; log; lookup; lower"},
		{"ab|", "abs; abspath"},
		{"|", "abs; local; var"},
		{"local.obj.|", "p"},
		{"each.|", ""},
		{"local.sec.|", ""},
		{"var.n|", "nn (non-null (nullable = false), explicit null uses the default); nnr (non-null (nullable = false), required input); nums (nullable, required input)"},
	} {
		before, after, _ := strings.Cut(tc.typed, "|")
		items := m.completion(parse("q.tf", newDocument("x = "+before+after+"\n")), 4+len(before)).([]object)
		var got []string
		for _, x := range items {
			label := x["label"].(string)
			if tc.typed == "|" && label != "var" && label != "local" && label != "abs" && label != "each" {
				continue
			}
			if x["detail"] != nil {
				label += " (" + x["detail"].(string) + ")"
			}
			got = append(got, label)
		}
		equalText(t, tc.typed, strings.Join(got, "; "), tc.want)
	}
	lines := strings.SplitAfter(m.files["main.tf"].text, "\n")
	for _, tc := range []struct {
		line        int
		after, want string // The cursor follows this text. want starts with the columns.
	}{
		{20, "var.", "13-18 var.z : string\nnullable, null default"},
		{33, "set ", ""},
		{36, "var.", "20-27 var.o.n : object\nrequired attribute, nullable"},
		{37, "var.", "23-31 var.nums : list of number\nnullable, required input"},
		{37, "ul ", ""},
		{38, "var.", "24-31 var.bym : map of string\nnullable, required input"},
		{39, "var.", "23-29 var.st : set of string\nnullable, required input"},
		{40, "var.", "24-32 var.nums : list of number\nnullable, required input"},
		{41, "var.", "20-28 var.nums : list of number\nnullable, required input"},
		{42, "var.", "20-25 var.z : string\nnullable, null default"},
		{43, "local.", "10-19 local.cyc : dynamic"},
		{57, "var.", "13-18 var.m : map of object\nnullable, required input"},
		{58, "each.", "13-25 each.value.a : number"},
		{61, "local.", "13-22 local.obj : object"},
		{62, "each.", "13-23 each.value : string"},
		{65, "local.", "13-24 local.mixed : object"},
		{66, "each.", "13-23 each.value : dynamic"},
		{69, "local.", "13-22 local.set : set of number"},
		{70, "each.", "13-23 each.value : bool"},
		{73, "var.", "13-19 var.lm : set of number\nnullable, explicit null overrides the default"},
		{75, "count.", ""},
	} {
		at := position{tc.line, strings.Index(lines[tc.line], tc.after) + len(tc.after)}
		result, code := m.request("textDocument/hover", "", "main.tf", nil, params{Position: at})
		got := ""
		if h, ok := result.(object); ok {
			r := h["range"].(span)
			got = fmt.Sprintf("%d-%d %s", r.Start.Character, r.End.Character, h["contents"].(object)["value"])
		}
		if code != 0 || got != tc.want {
			t.Errorf("line %d after %q: %q", tc.line, tc.after, got)
		}
	}
}
