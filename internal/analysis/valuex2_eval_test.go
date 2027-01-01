package analysis

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/zclconf/go-cty/cty"
)

func TestValueX2NullOperandScope(t *testing.T) {
	maybe := cty.UnknownVal(cty.String)
	obj := cty.ObjectVal(bindings{"nullable": maybe})
	ctx := &hcl.EvalContext{Variables: bindings{"each": cty.ObjectVal(bindings{"value": obj})}}
	m := &module{session: &session{Options: Options{Strict: true}}, items: map[string]*decl{
		"var.x": {done: true, val: maybe}, "local.x": {done: true, val: maybe},
		"var.null": {done: true, val: cty.NullVal(cty.String)}, "var.object": {done: true, val: obj},
		"var.sure": {done: true, val: cty.UnknownVal(cty.String).RefineNotNull()},
	}}
	for _, tc := range []struct {
		src, code string
		meta      bool
		concrete  bool
	}{
		{`length(var.x)`, "TFCK_NULL_USE", false, false},
		{`length((var.x))`, "TFCK_NULL_USE", false, false},
		{`length(var.x)`, "", false, true},
		{`length()`, "", false, false},
		{`join(var.x)`, "TFCK_NULL_USE", false, false},
		{`join("-", var.x, [])`, "", false, false},
		{`join("-", var.x)`, "TFCK_NULL_USE", false, false},
		{`length([var.x]...)`, "", false, false},
		{`var.x`, "", false, false},
		{`length(local.x)`, "", false, false},
		{`length(each.value.nullable)`, "", false, false},
		{`var.object`, "", false, false},
		{`var.null`, "", true, false},
		{`var.sure`, "", true, false},
		{`var.object.missing`, "", true, false},
		{`var.x`, "TFCK_NULL_META", true, false},
		{`var.x`, "", true, true},
		{`local.x`, "", true, false},
	} {
		t.Run(fmt.Sprintf("%s/meta=%t/concrete=%t", tc.src, tc.meta, tc.concrete), func(t *testing.T) {
			m.Concrete = tc.concrete
			m.report = Report{}
			m.seen = map[string]bool{}
			m.sources = map[string][]byte{"x.tf": []byte(tc.src)}
			e := valuesExpr(t, tc.src)
			if tc.meta {
				m.checkMetaNull(e)
			} else {
				m.checkNullUse(e, ctx)
			}
			got := m.report.Diagnostics
			if m.possible != 0 || (tc.code == "" && len(got) != 0) || (tc.code != "" && (len(got) != 1 || got[0].Code != tc.code || got[0].Certainty != "possible")) {
				t.Fatalf("wanted %q, got %+v (possible=%d)", tc.code, got, m.possible)
			}
			if tc.src == `length((var.x))` && tc.code != "" && (got[0].Range.Column != 9 || got[0].Range.EndColumn != 14) {
				t.Errorf("highlight the nullable operand, not the grouping: %+v", got[0].Range)
			}
		})
	}
}

func TestValueX2NullValidation(t *testing.T) {
	m := &module{session: &session{seen: map[string]bool{}}}
	m.items = map[string]*decl{
		"var.x": {done: true, val: cty.UnknownVal(cty.String).RefineNotNull()},
		"var.y": {done: true, val: cty.UnknownVal(cty.String)},
	}
	for _, tc := range []struct {
		src, block, code  string
		nonNull, concrete bool
	}{
		{`var.x != null`, "variable", "TFCK_NULL_VALIDATION", true, false},
		{`null == var.x`, "variable", "TFCK_NULL_CONFLICT", true, false},
		{`null == var.x`, "output", "", true, false},
		{`null == var.x`, "variable", "", true, true},
		{`null == var.x`, "variable", "", false, false},
		{`var.y == null`, "variable", "", true, false},
		{`null == var.y`, "variable", "", true, false},
		{`var.missing == null`, "variable", "", true, false},
		{`null == var.missing`, "variable", "", true, false},
		{`(missing ? "a" : "b") == null`, "variable", "", true, false},
		{`null == (missing ? "a" : "b")`, "variable", "", true, false},
	} {
		m.report = Report{}
		m.seen = map[string]bool{}
		m.current = &decl{block: &hcl.Block{Type: tc.block}, nonNull: tc.nonNull}
		m.Concrete = tc.concrete
		m.checkNullUse(valuesExpr(t, tc.src), nil)
		got := m.report.Diagnostics
		if (tc.code == "" && len(got) != 0) || (tc.code != "" && (len(got) != 1 || got[0].Code != tc.code)) {
			t.Errorf("%+v: got %+v", tc, got)
		}
	}
}

func TestValueX2OptionalLiteralKeys(t *testing.T) {
	m := &module{session: &session{Options: Options{Strict: true}}}
	defs := &typeexpr.Defaults{DefaultValues: map[string]cty.Value{
		"plain": cty.StringVal("fallback"), "none": cty.NullVal(cty.String), "4": cty.StringVal("fallback"),
	}}
	for _, tc := range []struct {
		key  hclsyntax.Expression
		warn bool
	}{
		{&hclsyntax.LiteralValueExpr{Val: cty.StringVal("plain")}, true},
		{&hclsyntax.LiteralValueExpr{Val: cty.StringVal("none")}, false},
		{&hclsyntax.LiteralValueExpr{Val: cty.StringVal("omitted")}, false},
		{&hclsyntax.LiteralValueExpr{Val: cty.StringVal("plain").Mark("sensitive")}, false},
		{&hclsyntax.LiteralValueExpr{Val: cty.NullVal(cty.String)}, false},
		{&hclsyntax.LiteralValueExpr{Val: cty.UnknownVal(cty.String)}, false},
		{&hclsyntax.LiteralValueExpr{Val: cty.NumberIntVal(4)}, false},
		{valuesExpr(t, `unknown.key`).(hclsyntax.Expression), false},
	} {
		m.report, m.seen = Report{}, map[string]bool{}
		m.checkOptional(nil, defs)
		m.checkOptional(&hclsyntax.ObjectConsExpr{Items: []hclsyntax.ObjectConsItem{{
			KeyExpr: tc.key, ValueExpr: &hclsyntax.LiteralValueExpr{Val: cty.NullVal(cty.DynamicPseudoType)},
		}}}, defs)
		got := m.report.Diagnostics
		if tc.warn && (len(got) != 1 || got[0].Code != "TFCK_OPTIONAL_DEFAULT") || !tc.warn && len(got) != 0 {
			t.Errorf("key %#v: got %+v; want warning=%t", tc.key, got, tc.warn)
		}
	}
}

func TestValueX2ReachingNullAliases(t *testing.T) {
	const src = `variable "enabled" { type = bool }
locals {
  alias = var.enabled ? "text" : null
  upper = upper(local.alias)
}
`
	r := check(t, snapshot(t, src))
	d := r.Diagnostics
	if len(d) != 1 || d[0].Code != "TFCK_NULL_USE" || d[0].Range.Line != 3 || len(d[0].Related) != 1 || d[0].Related[0].Line != 4 || d[0].Certainty != "possible" {
		t.Fatalf("expected a possible null from the alias, related to its use; got %+v", d)
	}
}

func TestValueX2EachNullEvidence(t *testing.T) {
	const src = `resource "terraform_data" "sample" {
  for_each = var.items
  input    = upper(each.value.text)
}`
	file, ds := hclsyntax.ParseConfig([]byte(src), "input.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	b := file.Body.(*hclsyntax.Body).Blocks[0].AsHCLBlock()
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}, current: &decl{block: b}, items: map[string]*decl{
		"var.items": {done: true, optional: cty.Map(cty.ObjectWithOptionalAttrs(map[string]cty.Type{"text": cty.String}, []string{"text"}))},
	}}
	ctx := &hcl.EvalContext{Variables: bindings{"each": cty.ObjectVal(bindings{"value": cty.ObjectVal(bindings{"text": cty.UnknownVal(cty.String)})})}}
	m.checkNullUse(attributes(b.Body)["input"].Expr, ctx)
	d := m.report.Diagnostics
	if len(d) != 1 || d[0].Code != "TFCK_NULL_USE" || d[0].Range.Line != 3 || d[0].Certainty != "possible" {
		t.Fatalf("expected a possible null from the optional field of an iterated input: %+v", d)
	}
}

func TestValueX2InputDefaultDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		constraint, src, want string
	}{
		{`list(string)`, `null`, "TFCK_NULL"},
		{`list(string)`, `{bad = 1}`, "TFCK_TYPE"},
		{`number`, `var.missing`, "TFCK_EXPRESSION"},
		{`map(number)`, `{count = 1, "count" = 2}`, "TFCK_DUPLICATE_KEY"},
	} {
		t.Run(tc.src, func(t *testing.T) {
			src := fmt.Sprintf("variable \"input\" {\n nullable = false\n type = %s\n default = %s\n}", tc.constraint, tc.src)
			file, ds := hclsyntax.ParseConfig([]byte(src), "input.tf", hcl.InitialPos)
			if ds.HasErrors() {
				t.Fatal(ds)
			}
			m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}, inputs: map[string]input{}}
			b := file.Body.(*hclsyntax.Body).Blocks[0].AsHCLBlock()
			m.variable(b, &decl{})
			found := false
			for _, d := range m.report.Diagnostics {
				found = found || d.Code == tc.want && d.Range.Line == 4
				if d.Code == "TFCK_DEFAULT_NON_NULL" && tc.want != "TFCK_DUPLICATE_KEY" {
					t.Errorf("an invalid default does not make the input optional: %+v", d)
				}
			}
			if !found {
				t.Fatalf("want %s on the default, got %+v", tc.want, m.report.Diagnostics)
			}
		})
	}
}

func TestValueX2VariableFlags(t *testing.T) {
	for _, flag := range []string{"sensitive", "ephemeral"} {
		src := fmt.Sprintf("variable \"input\" {\n type = string\n nullable = false\n %s = true\n const = true\n}", flag)
		file, ds := hclsyntax.ParseConfig([]byte(src), "input.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}}
		got := m.variable(file.Body.(*hclsyntax.Body).Blocks[0].AsHCLBlock(), &decl{})
		raw, _ := got.Unmark()
		d := m.report.Diagnostics
		if !got.HasMark(flag) || !raw.Range().DefinitelyNotNull() || len(d) != 1 || d[0].Code != "TFCK_META" || d[0].Range.Line != 5 {
			t.Errorf("%s: want a non-null marked unknown and a const declaration error, got %#v; %+v", flag, got, d)
		}
	}
}

func TestValueX2EnvironmentScope(t *testing.T) {
	for _, tc := range []struct {
		src, raw string
		want     cty.Value
		child    bool
	}{
		{`variable "input" {}`, `"literal"`, cty.StringVal(`"literal"`), false},
		{`variable "input" { type = string }`, `"literal"`, cty.StringVal(`"literal"`), false},
		{`variable "input" { type = any }`, `"literal"`, cty.StringVal("literal"), false},
		{`variable "input" { type = number }`, `42`, cty.NumberIntVal(42), false},
		{`variable "input" { type = string }`, `outside`, cty.StringVal("inside"), true},
	} {
		file, ds := hclsyntax.ParseConfig([]byte(tc.src), "input.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		m := &module{session: &session{ctx: t.Context(), Options: (Options{Strict: true}).withShared(), seen: map[string]bool{}, environment: map[string]string{"input": tc.raw}}, inputs: map[string]input{}}
		if tc.child {
			m.parent = &module{}
			m.inputs["input"] = input{v: cty.StringVal("inside")}
		}
		got := m.variable(file.Body.(*hclsyntax.Body).Blocks[0].AsHCLBlock(), &decl{})
		selected := m.inputs["input"].v
		if !got.RawEquals(tc.want) || selected == cty.NilVal || len(m.report.Diagnostics) != 0 {
			t.Errorf("%s child=%t: got %#v (selected=%#v), want %#v; diagnostics %+v", tc.src, tc.child, got, selected, tc.want, m.report.Diagnostics)
		}
	}
}

func TestValueX2OutputFailure(t *testing.T) {
	const src = `output "result" {
  type = string
  value = local.item
}`
	file, ds := hclsyntax.ParseConfig([]byte(src), "output.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	b := file.Body.(*hclsyntax.Body).Blocks[0].AsHCLBlock()
	for _, root := range []bool{true, false} {
		m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}, base: &hcl.EvalContext{}, items: map[string]*decl{
			"local.item": {done: true, val: cty.EmptyObjectVal.Mark("ephemeral")},
		}}
		if !root {
			m.parent = &module{}
		}
		d := &decl{}
		got := m.outputValue(b, d)
		want := cty.UnknownVal(cty.String).Mark("ephemeral")
		if !got.RawEquals(want) || !d.exact.Equals(cty.String) {
			t.Fatalf("root=%t: failed conversion returned %#v and exact type %#v", root, got, d.exact)
		}
		diags := m.report.Diagnostics
		if len(diags) != 2 || diags[0].Code != "TFCK_TYPE" || diags[1].Code != "TFCK_EPHEMERAL" || diags[1].Range.Line != 3 || strings.HasPrefix(diags[1].Message, "Root outputs") != root {
			t.Errorf("root=%t: wrong diagnostics %+v", root, diags)
		}
	}
}

func TestValueX2FiniteBoolDomain(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want cty.Value
	}{
		{`var.x || !var.x`, cty.True},
		{`var.x && !var.x`, cty.False},
		{`var.x != null`, cty.True},
		{`null`, cty.DynamicVal},
		{`false && var.x.a`, cty.DynamicVal},
		{`true || var.y`, cty.DynamicVal},
		{`false && (-var.x == null)`, cty.DynamicVal},
		{`true || (var.x == 0)`, cty.DynamicVal},
		{`(var.x == 0) || true`, cty.DynamicVal},
		{`!(true || length([]) > 0)`, cty.DynamicVal},
	} {
		if got := finiteBoolCondition(valuesExpr(t, tc.src), "x", true); !got.RawEquals(tc.want) {
			t.Errorf("%s: got %#v, want %#v", tc.src, got, tc.want)
		}
	}
}

type valuex2Unavailable struct{ hcl.Expression }

func (valuex2Unavailable) Value(*hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	panic("unavailable expression")
}

func TestValueX2UnavailableExpression(t *testing.T) {
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}, base: &hcl.EvalContext{}}
	e := valuex2Unavailable{hcl.StaticExpr(cty.True, hcl.Range{Filename: "input.tf", Start: hcl.InitialPos, End: hcl.InitialPos})}
	if got := m.valueForMarks(e, nil); !got.RawEquals(cty.DynamicVal) || len(m.report.Diagnostics) != 0 {
		t.Fatalf("mark probe: got %#v with %+v", got, m.report.Diagnostics)
	}
	got := m.eval(e, nil)
	d := m.report.Diagnostics
	if !got.RawEquals(cty.DynamicVal) || len(d) != 1 || d[0].Code != "TFCK_EVAL" || d[0].Severity != "deferred" || d[0].Range.File != "input.tf" {
		t.Fatalf("evaluation: got %#v with %+v", got, d)
	}
}

func TestValueX2FallbackResult(t *testing.T) {
	str := cty.String
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}, base: &hcl.EvalContext{Functions: builtin.Scope(t.TempDir())}, items: map[string]*decl{
		"local.value": {done: true, val: cty.UnknownVal(str), nonNull: true},
		"var.map":     {done: true, val: cty.UnknownVal(cty.Map(str))},
		"var.any":     {done: true, val: cty.DynamicVal},
		"var.number":  {done: true, val: cty.UnknownVal(cty.Number)},
		"var.flag":    {done: true, val: cty.UnknownVal(cty.Bool)},
	}}
	for _, tc := range []struct {
		src     string
		typ     cty.Type
		nonNull bool
	}{
		{`local.value`, str, true},
		{`try(local.value, null)`, str, true},
		{`try(var.map.key, "fallback")`, str, false},
		{`try(var.map.key, ["fallback"])`, cty.DynamicPseudoType, false},
		{`try(var.map.key, {}.missing)`, cty.DynamicPseudoType, false},
		{`try(var.any, "fallback")`, cty.DynamicPseudoType, false},
		{`try(var.flag ? var.number : var.number, "fallback")`, cty.DynamicPseudoType, false},
		{`can(var.number + 1)`, cty.Bool, true},
	} {
		got := m.eval(valuesExpr(t, tc.src), nil)
		if got.IsKnown() || !got.Type().Equals(tc.typ) || got.Range().DefinitelyNotNull() != tc.nonNull {
			t.Errorf("%s: got %#v, want an unknown %s (non-null=%t)", tc.src, got, tc.typ.FriendlyName(), tc.nonNull)
		}
	}
}

func TestValueX2ObjectKeyConversion(t *testing.T) {
	const src = `locals {
  numbered = {(1) = "valid"}
  null_key = {(tostring(null)) = "invalid"}
}
`
	r := check(t, snapshot(t, src))
	if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_EXPRESSION" || r.Diagnostics[0].Severity != "error" || r.Diagnostics[0].Range.Line != 3 {
		t.Fatalf("numeric keys convert to strings; null keys must produce an expression error: %+v", r.Diagnostics)
	}
}

func TestValueX2IncompleteNamespace(t *testing.T) {
	for _, src := range []string{`data.example`, `ephemeral.example`} {
		m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}, base: &hcl.EvalContext{}}
		got := m.eval(valuesExpr(t, src), nil)
		if !got.RawEquals(cty.DynamicVal) || m.report.Errors != 1 || len(m.report.Diagnostics) != 1 || m.report.Diagnostics[0].Code == "TFCK_EVAL" {
			t.Errorf("%s: got %#v, want an expression error rather than a panic: %+v", src, got, m.report.Diagnostics)
		}
	}
}

func TestValueX2ConditionFindings(t *testing.T) {
	const src = `variable "flag" { type = bool }
variable "items" { type = list(string) }
check "unknown_list" {
  assert {
    condition = var.items
    error_message = "Expected a bool."
  }
}
check "unknown_bool" {
  assert {
    condition = var.flag
    error_message = "Expected an input."
  }
}
check "nullable" {
  assert {
    condition = var.flag == null ? null : false
    error_message = "Expected non-null."
  }
}
variable "nonnull" {
  type = bool
  nullable = false
  validation {
    condition = var.nonnull || !var.nonnull
    error_message = "Excluded middle."
  }
}
variable "text" {
  type = string
  default = "true"
}
check "convertible" {
  assert {
    condition = var.text
    error_message = "A convertible string is a valid bool."
  }
}
variable "nonnull_list" {
  type = list(string)
  nullable = false
  default = []
  validation {
    condition = var.nonnull_list != null
    error_message = "Null is excluded by the input contract."
  }
}
`
	for _, concrete := range []bool{false, true} {
		config := src
		if concrete {
			config = strings.Replace(src, "condition = var.items", "condition = length(var.items) > 0", 1)
		}
		opt := snapshot(t, config)
		opt.IgnoreEnvironment = true
		opt.Concrete = concrete
		if concrete {
			opt.Files["input.tfvars"] = []byte("flag = false\nitems = []\nnonnull = true\n")
			opt.Vars = []string{"input.tfvars"}
		}
		want := map[int]string{5: "error", 11: "deferred", 17: "deferred", 35: "deferred"}
		if concrete {
			want = map[int]string{5: "warning", 11: "warning", 17: "warning"}
		}
		report, err := Analyze(t.Context(), opt)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range report.Diagnostics {
			if d.Code == "TFCK_CONDITION" {
				if want[d.Range.Line] != d.Severity || d.Range.Line == 5 && !concrete && (d.Expected != "bool" || !strings.HasPrefix(d.Actual, "list")) {
					t.Errorf("concrete=%t: unexpected condition finding %+v", concrete, d)
				}
				delete(want, d.Range.Line)
			}
		}
		if len(want) > 0 {
			t.Errorf("concrete=%t: missing %v (findings %+v)", concrete, want, report.Diagnostics)
		}
	}
}
