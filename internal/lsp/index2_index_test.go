package lsp

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func TestIndexedSpans(t *testing.T) {
	for _, tc := range []struct {
		text, name string
		a, z       int
		want       bool
	}{
		{`"é"`, "é", 0, 4, true}, {`""`, "", 0, 2, true},
		{`"`, `"`, 0, 1, true}, {`"x`, `"x`, 0, 2, true}, {`x"`, `x"`, 0, 2, true},
		{"a", "a", 0, 1, true}, {"a", "", 1, 1, false},
		{"a", "a", -1, 1, false}, {"a", "a", 0, 2, false}, {`"\u0061"`, "a", 0, 8, false},
	} {
		idx := &index{document: newDocument(tc.text)}
		a, z, ok := idx.raw(tc.name, hcl.Range{Start: hcl.Pos{Byte: tc.a}, End: hcl.Pos{Byte: tc.z}})
		if ok != tc.want || ok && tc.text[a:z] != tc.name {
			t.Errorf("raw(%q, %q, %d:%d) = %d:%d, %v", tc.text, tc.name, tc.a, tc.z, a, z, ok)
		}
	}
	idx := parse("main.tf", newDocument("result = var.item"))
	if len(idx.symbols) != 1 || idx.symbols[0].name != "var.item" || idx.symbols[0].end != len(idx.text) {
		t.Fatalf("reference at EOF: %+v", idx.symbols)
	}
	for _, expression := range []string{"resource", "var[\"item\"].member"} {
		idx := parse("main.tf", newDocument("result = "+expression))
		if len(idx.symbols) != 0 {
			t.Errorf("incomplete or dynamic reference indexed: %q: %+v", expression, idx.symbols)
		}
	}
	for _, tc := range []struct {
		text, name string
		end        int
		want       bool
	}{
		{"id", "id", 2, true}, {"id", "i", 3, false}, {"id", "long", 2, false}, {"wrong", "id", 2, false},
	} {
		idx := &index{document: newDocument(tc.text)}
		step := hcl.TraverseAttr{Name: tc.name, SrcRange: hcl.Range{End: hcl.Pos{Byte: tc.end}}}
		idx.output("call", step)
		if (len(idx.outputs) == 1) != tc.want {
			t.Errorf("output %q ending at %d in %q: %v", tc.name, tc.end, tc.text, idx.outputs)
		}
	}
	idx.output("", hcl.TraverseAttr{Name: "item", SrcRange: hcl.Range{End: hcl.Pos{Byte: len(idx.text)}}})
	if len(idx.outputs) != 0 {
		t.Fatal("indexed output without a module call")
	}
}

func TestLinkShapes(t *testing.T) {
	for _, tc := range []struct{ expr, output, path string }{
		{`module.call.answer.attribute`, "answer", ""}, {`module.call[0].answer`, "answer", ""},
		{`module.call[*].answer`, "answer", ""}, {`module.call[*]`, "", ""},
		{`module[*].answer`, "", ""}, {`var.call[*].answer`, "", ""},
		{`module.call.answer[*].sub`, "answer", ""}, {`(module.call)[*].answer`, "", ""},
		{`file("${path.module}/note.txt")`, "", "note.txt"},
		{`file("${path.module}${var.tail}")`, "", ""}, {`file("${var.module}/note.txt")`, "", ""},
		{`file("${module}/note.txt")`, "", ""}, {`file("${path.module.extra}/note.txt")`, "", ""},
		{`file("${1}/note.txt")`, "", ""}, {`file("${path.module}note.txt")`, "", ""},
		{`file("note.txt")`, "", ""}, {`file(var.path)`, "", ""},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			idx := parse("main.tf", newDocument("x = "+tc.expr))
			var outputs, paths []string
			for _, o := range idx.outputs {
				if o.call != "call" || idx.text[o.at.start:o.at.end] != o.name {
					t.Fatalf("bad output span: %+v", o)
				}
				outputs = append(outputs, o.name)
			}
			for _, p := range idx.paths {
				if idx.text[p.at.start:p.at.end] != p.path {
					t.Fatalf("bad file span: %+v", p)
				}
				paths = append(paths, p.path)
			}
			if strings.Join(outputs, ",") != tc.output || strings.Join(paths, ",") != tc.path {
				t.Fatalf("outputs %q, paths %q; want %q, %q", outputs, paths, tc.output, tc.path)
			}
		})
	}
	idx := parse("tests.tftest.hcl", newDocument(`run "external" {
  module {}
  variables {
    source = "./not-the-module"
    version = "1.2.3"
    input = 1
  }
  assert { condition = output }
}`))
	if len(idx.calls) != 1 || idx.calls[0].source != "" || idx.calls[0].version != "" || len(idx.calls[0].arguments) != 1 || idx.calls[0].arguments[0].name != "input" || len(idx.outputs) != 0 {
		t.Fatalf("unexpected test module links: %+v, %+v", idx.calls, idx.outputs)
	}
	for _, tc := range []struct {
		expr hcl.Expression
		want bool
	}{
		{hcl.StaticExpr(cty.NullVal(cty.String), hcl.Range{}), false},
		{hcl.StaticExpr(cty.UnknownVal(cty.String), hcl.Range{}), false},
		{hcl.StaticExpr(cty.True, hcl.Range{}), false},
		{hcl.StaticExpr(cty.StringVal(""), hcl.Range{}), true},
		{index2ValueWithError{hcl.StaticExpr(cty.StringVal("prefix"), hcl.Range{})}, false},
		{mustExpr(t, "var.source"), false},
		{mustExpr(t, `"${missing()}"`), false},
	} {
		if _, ok := literal(tc.expr); ok != tc.want {
			t.Errorf("literal(%#v) = %v, want %v", tc.expr, ok, tc.want)
		}
	}
	idx = parse("x.tf", newDocument(`resource "kind" "demo" {
  provider = fallback
  providers = { child = selected.alias, malformed = first.middle.first, other = "literal" }
}`))
	var refs []string
	for _, s := range idx.symbols {
		if !s.decl {
			refs = append(refs, s.name)
		}
	}
	if !slices.Equal(refs, []string{"provider.fallback", "provider.selected.alias"}) {
		t.Fatalf("provider references: %v", refs)
	}
}

type index2ValueWithError struct{ hcl.Expression }

func (e index2ValueWithError) Value(ctx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	v, _ := e.Expression.Value(ctx)
	return v, hcl.Diagnostics{&hcl.Diagnostic{Severity: hcl.DiagError, Summary: "incomplete expression"}}
}

func mustExpr(t *testing.T, s string) hcl.Expression {
	t.Helper()
	e, ds := hclsyntax.ParseExpression([]byte(s), "x.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	return e
}

func TestTypeProjections(t *testing.T) {
	const src = `variable "nums" { type = set(number) }
variable "seq" { type = list(string) }
variable "opaque" {
  type = list(object({ private_key = string }))
  sensitive = true
}
variable "inferred" {
  type = any
  default = { alpha = 1 }
}
locals {
  mapset = { for k, v in var.nums : tostring(v) => k... }
  listseq = [for i, v in var.seq : i + 1]
  hidden = [for x in var.opaque : x]
  mixed = {a = 1, b = "two"}
  same = {a = 1, b = 2}
}
resource "sample" "first" {
  for_each = local.mixed
  arg = each.value
}
resource "sample" "second" {
  for_each = local.same
  arg = each.value
}
`
	doc := newDocument(src)
	m := must(loadModule(t.Context(), newSnapshot().With(map[string]any{"x.tf": doc}), []string{"x.tf"}))
	idx := m.files["x.tf"]
	for _, tc := range []struct {
		name string
		typ  cty.Type
	}{
		{"local.mapset", cty.Map(cty.List(cty.Number))}, {"local.listseq", cty.List(cty.Number)},
		{"local.hidden", cty.DynamicPseudoType}, {"var.inferred.alpha", cty.Number},
	} {
		if got := m.describe(idx, 0, tc.name); !got.Equals(tc.typ) {
			t.Errorf("%s: %s, want %s", tc.name, got.FriendlyName(), tc.typ.FriendlyName())
		}
	}
	for i, typ := range []cty.Type{cty.DynamicPseudoType, cty.Number} {
		pos := strings.Index(src, "arg = each.value")
		if i == 1 {
			pos = strings.LastIndex(src, "arg = each.value")
		}
		if got := m.describe(idx, pos, "each.value"); !got.Equals(typ) {
			t.Errorf("each scope %d: %s", i, got.FriendlyName())
		}
	}
	scope := idx.scopes[0]
	for _, pos := range []int{scope.start, scope.end} {
		if got := m.describe(idx, pos, "each.key"); !got.Equals(cty.String) {
			t.Errorf("scope boundary %d: %s", pos, got.FriendlyName())
		}
	}
	for _, pos := range []int{scope.arg.Range.Start.Byte, scope.arg.Range.End.Byte} {
		if got := m.describe(idx, pos, "each.key"); !got.Equals(cty.DynamicPseudoType) {
			t.Errorf("each leaks into for_each at %d", pos)
		}
	}
	_ = m.evaluate(mustExpr(t, "var"))
	for _, text := range []string{"path.module", "unknown.root"} {
		if got := m.evaluate(mustExpr(t, text)); !got.RawEquals(cty.DynamicVal) {
			t.Errorf("%s: %s", text, got.GoString())
		}
	}
	pos := strings.Index(src, "each.value") + 2
	if items := m.completion(idx, pos).([]object); !reflect.DeepEqual(items, []object{{"label": "each"}}) {
		t.Errorf("each completion: %v", items)
	}
}

func TestCompletionNameAndJSONScope(t *testing.T) {
	const src = `variable "key2name" {}
variable "key-name" {}
variable "keyq́name" {}
`
	m := must(loadModule(t.Context(), newSnapshot().With(map[string]any{"main.tf": newDocument(src)}), []string{"main.tf"}))
	for _, tc := range []struct{ prefix, name string }{{"key2", "key2name"}, {"key-", "key-name"}, {"keyq́", "keyq́name"}} {
		text := "var." + tc.prefix
		items := m.completion(parse("main.tf", newDocument(text)), len(text)).([]object)
		if len(items) != 1 || items[0]["label"] != tc.name {
			t.Errorf("prefix %q: %v", tc.prefix, items)
		}
	}
	const json = `{"resource":{"example":{"item":{"arg":"${each.value}","for_each":{"a":true}}}}}`
	idx := parse("main.tf.json", newDocument(json))
	if got := m.describe(idx, strings.Index(json, "each.value"), "each.value"); !got.Equals(cty.Bool) {
		t.Errorf("earlier JSON argument is outside its for_each scope: %s", got.FriendlyName())
	}
}

func TestMergedContracts(t *testing.T) {
	base := newDocument(`variable "v" {
  default = "old"
  type = string
}
output "result" { value = 1 }
output "typed" { value = 1 }
variable "model" {
  type = object({ implicit = optional(string), explicit = optional(string, null), stable = optional(string, "hidden") })
}`)
	override := newDocument(`variable "v" { type = any }
variable "v" { nullable = false }
output "result" { value = "updated" }
output "typed" {
  type = string
  value = "updated"
}
locals { override_only = 1 }
`)
	m := must(loadModule(t.Context(), newSnapshot().With(map[string]any{"x.tf": base, "override.tf": override}), []string{"override.tf", "x.tf"}))
	if got := m.value("var.v"); !got.RawEquals(cty.StringVal("old")) {
		t.Errorf("merged value: %s", got.GoString())
	}
	if got := m.value("output.result"); !got.RawEquals(cty.StringVal("updated")) {
		t.Errorf("merged output: %s", got.GoString())
	}
	if got := m.value("output.typed"); !got.RawEquals(cty.UnknownVal(cty.String)) {
		t.Errorf("typed output: %s", got.GoString())
	}
	if got := m.metadata("var.v"); got != "non-null (nullable = false), explicit null uses the default" {
		t.Errorf("merged hint: %s", got)
	}
	for _, key := range []string{"implicit", "explicit", "stable"} {
		got := m.metadata("var.model." + key)
		if strings.Contains(got, "non-null") != (key == "stable") || strings.Contains(got, "hidden") || got == "" {
			t.Errorf("%s: %q", key, got)
		}
	}
	for key := range m.addresses {
		if key == "local.override_only" {
			t.Fatal("override-only name enters completion")
		}
	}
	for _, v := range []cty.Value{cty.StringVal("invalid"), cty.UnknownVal(cty.Bool), cty.NullVal(cty.Bool)} {
		s := &symbol{}
		variable(hcl.Attributes{"nullable": {Expr: hcl.StaticExpr(v, hcl.Range{})}}, s)
		if !s.contract.nullable {
			t.Errorf("incomplete flag became non-nullable: %s", v.GoString())
		}
	}
	for _, tc := range []struct{ expr, fallback string }{{"var.missing", "unknown"}, {"null", "null"}, {"false", "non-null"}} {
		idx := parse("x.tf", newDocument(fmt.Sprintf("variable \"v\" { default = %s }", tc.expr)))
		if got := idx.declarations["var.v"].contract.fallback; got != tc.fallback {
			t.Errorf("fallback %s: %s", tc.expr, got)
		}
	}
}
