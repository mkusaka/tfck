package analysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func TestReachX2FallbackEagerArguments(t *testing.T) {
	const src = `variable "obj" {
  type = object({ required = string, maybe = optional(string), defaulted = optional(string, "yes") })
}
variable "m" {
  type = map(string)
  nullable = false
}
variable "k" {
  type = string
  nullable = false
}
variable "seq" { type = list(number) }
variable "flag" { type = bool }
variable "safe_obj" {
  type = object({ required = string, maybe = optional(string) })
  nullable = false
}
`
	for _, tc := range []struct{ expr, code, message string }{
		{`try(null, "fallback")`, "TFCK_TRY", "returns null here"},
		{`try(15, "fallback")`, "TFCK_TRY", "cannot fail"},
		{`var.obj != null ? can(var.obj.defaulted) : false`, "TFCK_CAN", "succeeds whenever"},
		{`var.obj != null ? can(var.obj.maybe) : false`, "TFCK_CAN", "even for null"},
		{`var.obj != null ? can(var.obj.missing) : false`, "TFCK_CAN", ""},
		{`[var.obj != null ? can(var.obj.required) : false, can(var.obj.required)]`, "TFCK_CAN", "even for null"},
		{`var.obj != null ? (var.obj.maybe != null ? can(var.obj.maybe) : false) : false`, "TFCK_CAN", "succeeds whenever"},
		{`var.obj != null ? false : can(var.obj.required)`, "TFCK_CAN", ""},
		{`var.m != null ? can(var.m.missing) : false`, "TFCK_CAN", ""},
		{`coalesce(var.obj.maybe, "fallback")`, "TFCK_COALESCE", ""},
		{`coalesce(var.safe_obj.maybe, "fallback")`, "TFCK_COALESCE", ""},
		{`coalesce([1], [2])`, "TFCK_COALESCE", ""},
		{`coalesce("first", var.m["missing"])`, "TFCK_COALESCE", ""},
		{`coalesce(var.flag ? "yes" : "no", "fallback")`, "TFCK_COALESCE", ""},
		{`coalesce("first", var.flag ? "yes" : "no")`, "TFCK_COALESCE", ""},
		{`coalescelist([1], var.flag ? [2] : [3])`, "TFCK_COALESCELIST", ""},
		{`coalesce(1, null, "")`, "TFCK_COALESCE", "cannot supply a fallback"},
		{`coalesce(1, 2)`, "TFCK_COALESCE", "first value always wins"},
		{`coalescelist([1], [], var.seq)`, "TFCK_COALESCELIST", ""},
		{`coalescelist([1], var.m["missing"])`, "TFCK_COALESCELIST", ""},
		{`coalescelist([1], "not a list")`, "TFCK_COALESCELIST", ""},
		{`coalescelist([1], [])`, "TFCK_COALESCELIST", "A nonempty tuple already supplies"},
		{`lookup(var.safe_obj, "maybe", "fallback")`, "TFCK_LOOKUP", "supplies the optional key"},
		{`lookup(var.safe_obj, "required", "fallback")`, "TFCK_LOOKUP", "object declares this key"},
		{`lookup(var.safe_obj, "${true ? "maybe" : "required"}", "fallback")`, "TFCK_LOOKUP", ""},
		{`lookup(var.m, "required", "fallback")`, "TFCK_LOOKUP", ""},
		{`lookup(var.obj, "maybe", "fallback")`, "TFCK_LOOKUP", ""},
		{`can(lookup(var.m, var.k, var.m["missing"]))`, "TFCK_CAN", ""},
		{`can(lookup(var.m, var.k, var.flag ? "a" : "b"))`, "TFCK_CAN", ""},
		{`can(lookup(var.m, var.k, var.obj))`, "TFCK_CAN", ""},
		{`can(lookup(var.m, var.m["missing"], "fallback"))`, "TFCK_CAN", ""},
		{`can(lookup(var.m, var.obj, "fallback"))`, "TFCK_CAN", ""},
		{`can(lookup(var.safe_obj, var.k, "fallback"))`, "TFCK_CAN", ""},
		{`can(lookup(var.m, var.k, "fallback"))`, "TFCK_CAN", "cannot test membership"},
		{`can(lookup([var.m, var.k, "fallback"]...))`, "TFCK_CAN", ""},
		{`can(length(var.m))`, "TFCK_CAN", "succeeds whenever"},
		{`can(var.m["x"])`, "TFCK_CAN", ""},
		{`can(lookup(var.m, var.k))`, "TFCK_CAN", ""},
		{`try([null, "fallback"]...)`, "TFCK_TRY", ""},
		{`try()`, "TFCK_TRY", ""},
	} {
		opt := snapshot(t, src+"locals { target = "+tc.expr+" }\n")
		var got []string
		for _, d := range check(t, opt).Diagnostics {
			if d.Code == tc.code {
				got = append(got, d.Message)
			}
		}
		if tc.message == "" && len(got) != 0 || tc.message != "" && (len(got) != 1 || !strings.Contains(got[0], tc.message)) {
			t.Errorf("%s: %s messages = %v, want %q", tc.expr, tc.code, got, tc.message)
		}
	}
}

func TestReachX2NullBranchNotFixedByCaller(t *testing.T) {
	const reusable = `variable "value" { type = string }
output "test" { value = var.value != null ? "given" : "fallback" }
`
	for _, tc := range []string{"child", "tfvars"} {
		opt := snapshot(t, reusable)
		if tc == "child" {
			opt = childSnapshot(t, `module "child" {
  source = "./child"
  value = "one invocation"
}`)
			opt.Files["child/main.tf"] = []byte(reusable)
		} else {
			opt.Vars = []string{"explicit.tfvars"}
			opt.Files["explicit.tfvars"] = []byte(`value = "one invocation"`)
		}
		opt.FixSources = true
		for _, d := range check(t, opt).Diagnostics {
			if d.Code == "TFCK_NULL_BRANCH" {
				t.Errorf("%s: one assignment must not make the other branch unreachable: %+v", tc, d)
			}
		}
	}
}

func TestReachX2ConversionEditSafety(t *testing.T) {
	const src = `variable "n" { type = number }
variable "dynamic_key" { type = string }
locals {
  constructed = tolist([1])
  constructed_set = toset([true])
  constructed_map = tomap({ key = 1 })
  marked = tolist([sensitive(1)])
  needs_eval = tolist([1 + 2])
  partial = tolist([var.n])
  computed_key = tomap({ ("${upper("key")}") = 1 })
  indirect = local.constructed
}
`
	for _, tc := range []struct {
		expr string
		want string
	}{
		{`tostring(5)`, ""},
		{`tonumber(true)`, ""},
		{`tobool(1)`, ""},
		{`tolist(local.constructed_set)`, ""},
		{`toset(local.constructed)`, ""},
		{`tomap(local.constructed)`, ""},
		{`tostring(local.constructed_map)`, ""},
		{`tonumber(1)`, "fix"},
		{`tobool(true)`, "fix"},
		{`tostring("one")`, "fix"},
		{`tolist(local.constructed)`, "fix"},
		{`toset(local.constructed_set)`, "fix"},
		{`tomap(local.constructed_map)`, "fix"},
		{`tolist(local.marked)`, "warning"},
		{`tolist(local.needs_eval)`, "warning"},
		{`tolist(local.partial)`, "warning"},
		{`tolist(local.indirect)`, "warning"},
		{`tomap(local.computed_key)`, "warning"},
	} {
		for _, fix := range []bool{false, true} {
			want := tc.want
			if !fix && want == "fix" {
				want = "warning"
			}
			opt := snapshot(t, src+"output \"result\" { value = "+tc.expr+" }\n")
			opt.FixSources = fix
			var got []string
			for _, d := range check(t, opt).Diagnostics {
				if d.Code == "TFCK_CONVERSION" && d.Range.Line == strings.Count(src, "\n")+1 {
					if d.IdentityConversion {
						got = append(got, "fix")
					} else {
						got = append(got, "warning")
					}
				}
			}
			if strings.Join(got, ",") != want {
				t.Errorf("%s (fix sources %t): got %v, want %q", tc.expr, fix, got, want)
			}
		}
	}
}

func TestReachX2HiddenTraversalScopes(t *testing.T) {
	const src = `variable "rows" { type = list(object({ label = string })) }
variable "other" { type = list(object({ detail = string })) }
variable "index" { type = number }
locals {
  result = [
    [for var in var.rows : can(var.label)],
    can(var.rows[0].lable),
    [for x in var.rows : [[for x in var.other : can(x.detail)], can(x.lable)]],
    can((var.rows[0].lable).field),
    can(var.rows[0].lable[var.index]),
    can((var.rows[0])[("lable")]),
    lookup(var.rows[0], 0, "fallback"),
    lookup(var.rows[0], null, "fallback"),
  ]
}
`
	var got []string
	for _, d := range check(t, snapshot(t, src)).Diagnostics {
		if d.Code == "TFCK_HIDDEN_ATTRIBUTE" {
			got = append(got, fmt.Sprintf("%d:%s", d.Range.Line, d.Actual))
		}
	}
	slices.Sort(got)
	if want := []string{"10:lable", "11:lable", "7:lable", "8:lable", "9:lable"}; !slices.Equal(got, want) {
		t.Errorf("hidden traversal findings = %v, want %v", got, want)
	}

	m := reachx2Module(t)
	w := &fallbackWalker{module: m, types: map[string]cty.Type{"each": cty.String}}
	e := valuesExpr(t, `[for each in [1] : [for each in [2] : each]]`)
	hclsyntax.Walk(e.(hclsyntax.Expression), w)
	if w.nested != 0 || len(w.loops) != 0 || w.types["each"] != cty.String {
		t.Errorf("iterator scope escaped: nested=%d, loops=%d, type=%#v", w.nested, len(w.loops), w.types["each"])
	}
}

func TestReachX2IdentityRefusesUnverifiedCollections(t *testing.T) {
	m := reachx2Module(t)
	list := cty.List(cty.Number)
	value := cty.ListVal([]cty.Value{cty.Zero})
	literal := valuesExpr(t, `tolist([0])`)
	for _, tc := range []struct {
		name, src string
		d         *decl
		typ       cty.Type
		shadow    bool
	}{
		{"absent", `local.x`, nil, list, false},
		{"not ready", `local.x`, &decl{expr: literal, val: value}, list, false},
		{"invalid", `local.x`, &decl{done: true, invalid: true, expr: literal, val: value}, list, false},
		{"missing value", `local.x`, &decl{done: true, expr: literal}, list, false},
		{"unknown child", `local.x`, &decl{done: true, expr: literal, val: cty.ListVal([]cty.Value{cty.UnknownVal(cty.Number)})}, list, false},
		{"marked child", `local.x`, &decl{done: true, expr: literal, val: cty.ListVal([]cty.Value{cty.Zero.Mark("sensitive")})}, list, false},
		{"nonliteral map value", `local.x`, &decl{done: true, expr: valuesExpr(t, `tomap({ x = 1 + 2 })`), val: cty.MapVal(bindings{"x": cty.NumberIntVal(3)})}, cty.Map(cty.Number), false},
		{"multiple arguments", `local.x`, &decl{done: true, expr: valuesExpr(t, `tolist([0], [1])`), val: value}, list, false},
		{"different type", `local.x`, &decl{done: true, expr: literal, val: value}, cty.List(cty.String), false},
		{"conversion through attribute", `local.x.inner`, &decl{done: true, expr: literal, val: value}, list, false},
		{"shadowed", `local.x`, &decl{done: true, expr: literal, val: value}, list, true},
		{"not a conversion", `local.x`, &decl{done: true, expr: valuesExpr(t, `concat([0])`), val: value}, list, false},
		{"non-call", `local.x`, &decl{done: true, expr: valuesExpr(t, `var.x`), val: value}, list, false},
		{"expansion", `local.x`, &decl{done: true, expr: valuesExpr(t, `tolist([[0]]...)`), val: value}, list, false},
		{"not a local", `var.x`, &decl{done: true, expr: literal, val: value}, list, false},
	} {
		m.items["local.x"], m.items["var.x"] = tc.d, tc.d
		w := &fallbackWalker{module: m, types: map[string]cty.Type{}}
		if tc.shadow {
			w.types["local"] = cty.Object(map[string]cty.Type{"x": list})
		}
		if w.identityConversion(valuesExpr(t, tc.src).(hclsyntax.Expression), tc.typ) {
			t.Errorf("%s: edit approved without a verified literal construction", tc.name)
		}
	}
	// A typed literal can arise from synthetic expressions without source text.
	w := &fallbackWalker{module: m}
	for _, tc := range []struct {
		val  cty.Value
		typ  cty.Type
		want bool
	}{{cty.Zero, cty.Number, true}, {cty.Zero, cty.String, false}, {value, list, false}} {
		if got := w.identityConversion(&hclsyntax.LiteralValueExpr{Val: tc.val, SrcRange: hcl.Range{}}, tc.typ); got != tc.want {
			t.Errorf("%#v as %#v: safe edit = %t, want %t", tc.val, tc.typ, got, tc.want)
		}
	}
}

func TestReachX2FallbackProofBoundaries(t *testing.T) {
	m := reachx2Module(t)
	m.base = &hcl.EvalContext{}
	for _, tc := range []struct{ name, typ string }{
		{"map", "map(string)"}, {"unknown", "map(string)"}, {"object", "object({ x = string })"}, {"num", "number"}, {"typednull", "list(number)"}, {"text", "string"}, {"nonnulltext", "string"},
	} {
		d := reachx2Input(t, m, tc.name, "type = "+tc.typ)
		d.nonNull = tc.name != "unknown" && tc.name != "typednull" && tc.name != "text"
	}
	m.items["var.typednull"].val = cty.NullVal(cty.List(cty.Number))
	m.items["var.nonnulltext"].val = cty.StringVal("here")
	m.items["local.alias"] = &decl{expr: valuesExpr(t, `var.nonnulltext`)}
	m.items["local.constant"] = &decl{expr: valuesExpr(t, `123`)}
	m.items["local.cycle"] = &decl{expr: valuesExpr(t, `local.cycle`)}
	m.items["module.sample"] = &decl{}
	m.parent = reachx2Module(t)
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`var.nonnulltext`, true}, {`local.alias`, true}, {`var.num`, false}, {`local.constant`, false}, {`module.sample.x`, false}, {`local.cycle`, true},
	} {
		w := &fallbackWalker{module: m}
		if got := w.dependsOnCaller(valuesExpr(t, tc.src), 0); got != tc.want {
			t.Errorf("%s: caller dependence = %t, want %t", tc.src, got, tc.want)
		}
	}
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`core::lookup(var.map, "x", null)`, true}, {`lookup(var.map, var.nonnulltext, "fallback")`, true},
		{`lookup(var.unknown, "x", "fallback")`, false}, {`lookup(var.object, "x", "fallback")`, false},
		{`lookup(var.map["x"], "x", "fallback")`, false}, {`lookup(var.map, var.object, "fallback")`, false},
		{`lookup(var.map, var.map["key"], "fallback")`, false}, {`lookup(var.map, var.text, "fallback")`, false},
		{`lookup(var.map, "x", var.map["y"])`, false}, {`lookup(var.map, "x", var.num)`, false},
		{`lookup(var.map, "x", var.typednull)`, false}, {`other(var.map, "x", "fallback")`, false},
		{`lookup(var.map, "x", ["fallback"]...)`, false}, {`lookup(var.map, "x")`, false},
	} {
		w := &fallbackWalker{module: m}
		if got := w.totalLookup(valuesExpr(t, tc.src).(hclsyntax.Expression)); got != tc.want {
			t.Errorf("%s: proved total lookup = %t, want %t", tc.src, got, tc.want)
		}
	}
	for _, tc := range []struct{ name, def string }{{"object", "object({ x = string })"}, {"map", "map(string)"}, {"broken", "object(string)"}} {
		m.items["var."+tc.name] = &decl{block: reachx2Block(t, `variable "`+tc.name+`" { type = `+tc.def+` }`)}
	}
	m.items["var.deferred"] = &decl{deferred: true, block: m.items["var.object"].block}
	m.items["var.empty"] = &decl{}
	w := &fallbackWalker{module: m}
	for _, name := range []string{"absent", "empty", "deferred", "broken", "map"} {
		if got, _ := w.declaredKey(valuesExpr(t, "var."+name), "x"); got {
			t.Errorf("var.%s does not declare an object key", name)
		}
	}
	if got, _ := w.declaredKey(valuesExpr(t, `var.object`), "absent"); got {
		t.Error("a key outside the declared object type cannot be promised")
	}
}

func TestReachX2DynamicBindingsStayInScope(t *testing.T) {
	m := reachx2Module(t)
	d := reachx2Input(t, m, "source", `type = map(object({ name = string }))`)
	const src = `resource "fixture" "test" {
  for_each = var.source
  unrelated { attr = 1 }
  dynamic "nested" {
    for_each = var.source
    missing_content { attr = 2 }
    content { attr = nested.value.name }
  }
}`
	m.current = &decl{block: reachx2Block(t, src)}
	body := m.current.block.Body.(*hclsyntax.Body)
	inner := body.Blocks[1].Body
	vars := bindings{"each": cty.DynamicVal, "nested": cty.DynamicVal}
	want := cty.Object(map[string]cty.Type{"key": cty.String, "value": d.exact.ElementType()})
	for _, tc := range []struct {
		e    hcl.Expression
		typ  cty.Type
		each cty.Type
	}{
		{body.Blocks[0].Body.Attributes["attr"].Expr, cty.DynamicPseudoType, want},
		{inner.Attributes["for_each"].Expr, cty.DynamicPseudoType, want},
		{inner.Blocks[0].Body.Attributes["attr"].Expr, cty.DynamicPseudoType, want},
		{inner.Blocks[1].Body.Attributes["attr"].Expr, want, want},
	} {
		types := m.bindingTypes(tc.e, vars)
		if !types["nested"].Equals(tc.typ) || !types["each"].Equals(tc.each) {
			t.Errorf("%v: unexpected iterator types %#v", tc.e.Range(), types)
		}
	}
	e := inner.Blocks[1].Body.Attributes["attr"].Expr
	other, ds := hclsyntax.ParseExpression(e.Range().SliceBytes([]byte(src)), "other.tf", e.Range().Start)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	if got := m.bindingTypes(other, vars)["nested"]; got != cty.DynamicPseudoType {
		t.Errorf("dynamic binding escaped to another file: %#v", got)
	}
	for _, source := range []string{
		`resource "fixture" "test" {
  dynamic "nested" {
    content { attr = 1 }
  }
}`,
		`resource "fixture" "test" {
  dynamic "nested" {
    for_each = var.source
    iterator = 1
    content { attr = 1 }
  }
}`,
	} {
		m.current.block = reachx2Block(t, source)
		b := m.current.block.Body.(*hclsyntax.Body)
		e := b.Blocks[0].Body.Blocks[0].Body.Attributes["attr"].Expr
		if got := m.bindingTypes(e, vars)["nested"]; got != cty.DynamicPseudoType {
			t.Errorf("invalid iterator declaration provided binding %#v", got)
		}
	}
}
