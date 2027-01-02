package analysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

func TestReachX2KeyCoverage(t *testing.T) {
	m := reachx2Module(t)
	m.items["var.key"] = &decl{done: true, val: cty.UnknownVal(cty.String), block: reachx2Block(t, `variable "key" {
  type = string
  validation {
    condition = contains(["a", "b", "c"], var.key)
    error_message = "Choose a supported key."
  }
}`)}
	x := valuesExpr(t, `local.entries[var.key]`).(*hclsyntax.IndexExpr)
	for mask := range 8 {
		entries := bindings{}
		wantMissing := ""
		for i, k := range []string{"a", "b", "c"} {
			if mask&(1<<i) != 0 {
				entries[k] = cty.StringVal(k)
			} else if wantMissing == "" {
				wantMissing = k
			}
		}
		for _, v := range []cty.Value{cty.ObjectVal(entries), ctxMap(entries)} {
			for _, tc := range []struct {
				value cty.Value
				want  string
			}{
				{v, wantMissing}, {v.Mark("sensitive"), ""}, {cty.NullVal(v.Type()), ""}, {cty.UnknownVal(v.Type()), ""},
			} {
				ctx := &hcl.EvalContext{Variables: bindings{"local": cty.ObjectVal(bindings{"entries": tc.value})}}
				m.report.Diagnostics = nil
				clear(m.seen)
				m.checkKeyCoverage(x, ctx)
				got := m.report.Diagnostics
				if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || got[0].Code != "TFCK_KEY_COVERAGE" || got[0].Certainty != "possible" || got[0].Actual != fmt.Sprintf("%q", tc.want)) {
					t.Errorf("%#v: findings %+v, first missing key %q", tc.value, got, tc.want)
				}
				if m.possible != 0 {
					t.Fatal("key coverage changed the certainty of subsequent analyses")
				}
			}
		}
	}
}

func ctxMap(entries bindings) cty.Value {
	if len(entries) == 0 {
		return cty.MapValEmpty(cty.String)
	}
	return cty.MapVal(entries)
}

func TestReachX2EntryCoverage(t *testing.T) {
	m := reachx2Module(t)
	m.items["var.key"] = &decl{done: true, val: cty.UnknownVal(cty.String), block: reachx2Block(t, `variable "key" {
  validation {
    condition = contains(["keep", "skip"], var.key)
    error_message = "Choose a supported key."
  }
}`)}
	row := cty.ObjectVal(bindings{"child": cty.ObjectVal(bindings{"label": cty.StringVal("here")})})
	for _, tc := range []struct {
		src     string
		entries cty.Value
		want    string
	}{
		{`local.entries[var.key].child.label`, cty.ObjectVal(bindings{"keep": row, "skip": cty.EmptyObjectVal}), "skip"},
		{`local.entries[var.key].child.label`, cty.ObjectVal(bindings{"keep": row, "skip": row, "excluded": cty.EmptyObjectVal}), ""},
		{`local.entries[var.key].child.label`, cty.ObjectVal(bindings{"keep": row, "skip": cty.EmptyObjectVal}).Mark("sensitive"), ""},
		{`local.entries[var.key].child.label`, cty.UnknownVal(cty.Object(map[string]cty.Type{"keep": row.Type(), "skip": cty.EmptyObject})), ""},
		{`local.entries[var.key].child.label`, cty.NullVal(cty.Object(map[string]cty.Type{"keep": row.Type(), "skip": cty.EmptyObject})), ""},
		{`local.entries[var.key].child.label`, cty.ListVal([]cty.Value{row}), ""},
		{`lookup(local.entries, var.key, {}).label`, cty.EmptyObjectVal, "lookup"},
		{`lookup([local.entries, var.key, {}]...).label`, cty.EmptyObjectVal, ""},
		{`other_function(local.entries, var.key, {}).label`, cty.EmptyObjectVal, ""},
		{`lookup(local.entries, var.key, null).label`, cty.EmptyObjectVal, ""},
		{`lookup(local.entries, var.key, local.null).label`, cty.EmptyObjectVal, ""},
		{`lookup(local.entries, var.key, local.unknown).label`, cty.EmptyObjectVal, ""},
		{`lookup(local.entries, var.key, local.marked).label`, cty.EmptyObjectVal, ""},
		{`lookup(local.entries, var.key, []).label`, cty.EmptyObjectVal, ""},
		{`lookup(local.entries, var.key, {})[0]`, cty.EmptyObjectVal, ""},
	} {
		ctx := &hcl.EvalContext{Variables: bindings{
			"var": cty.ObjectVal(bindings{"key": cty.UnknownVal(cty.String)}),
			"local": cty.ObjectVal(bindings{
				"entries": tc.entries, "marked": cty.EmptyObjectVal.Mark("sensitive"), "unknown": cty.UnknownVal(cty.EmptyObject), "null": cty.NullVal(cty.EmptyObject),
			}),
		}}
		m.report.Diagnostics = nil
		clear(m.seen)
		m.checkEntryAttributes(valuesExpr(t, tc.src).(*hclsyntax.RelativeTraversalExpr), ctx)
		got := m.report.Diagnostics
		if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || got[0].Code != "TFCK_KEY_COVERAGE" || got[0].Certainty != "possible" || tc.want == "lookup" && !strings.Contains(got[0].Message, "default of lookup") || tc.want != "lookup" && got[0].Actual != tc.want) {
			t.Errorf("%s with %#v: findings %+v, want %q", tc.src, tc.entries, got, tc.want)
		}
		if m.possible != 0 {
			t.Fatal("entry coverage changed the certainty of subsequent analyses")
		}
	}
}

func TestReachX2ComparisonShapes(t *testing.T) {
	opt := snapshot(t, `variable "tuple" { type = tuple([number]) }
variable "rows" { type = list(object({ name = string })) }
variable "map" { type = map(number) }
variable "empty" { type = object({}) }
variable "obj" { type = object({ a = string }) }
locals {
  a = var.tuple == [5]
  b = var.empty == {}
  c = var.obj == { a = "a" }
  d = var.tuple == {}
  e = var.empty == []
  f = var.obj == {}
  g = var.map["key"] == "5"
  h = [for var in var.rows : var.name == "ok"]
  i = var.obj.a == "ok"
  j = [for var in var.rows : [for var in var.rows : var.name == "ok"]]
  k = var.obj.a == 5
  l = local.missing == []
  m = var.missing == []
}
`)
	var got []int
	for _, d := range check(t, opt).Diagnostics {
		if d.Code == "TFCK_COMPARE" {
			got = append(got, d.Range.Line)
		}
	}
	if want := []int{10, 11, 12, 13, 17}; !slices.Equal(got, want) {
		t.Errorf("impossible comparisons on lines %v, want %v", got, want)
	}

	opt = snapshot(t, `variable "choice" {
  type = string
  validation {
    condition = contains(["a", "b"], var.choice)
    error_message = "Choose a or b."
  }
}
variable "suffix" { type = string }
output "test" { value = var.choice == "a${var.suffix}" }
`)
	for _, d := range check(t, opt).Diagnostics {
		if d.Code == "TFCK_COMPARE" {
			t.Errorf("an interpolated operand is not a constant: %+v", d)
		}
	}
}

func TestReachX2FlowSourceRanges(t *testing.T) {
	m := reachx2Module(t)
	b := reachx2Block(t, `variable "choice" {
  validation {
    condition = var.choice == "kept"
    error_message = "Invalid choice."
  }
}`)
	r := b.Body.(*hclsyntax.Body).SrcRange
	if !m.within(r, b) {
		t.Error("the exact body range must be within the declaration")
	}
	for _, outside := range []hcl.Range{
		{Filename: "another.tf", Start: r.Start, End: r.End},
		{Filename: r.Filename, Start: hcl.InitialPos, End: r.End},
		{Filename: r.Filename, Start: r.Start, End: hcl.Pos{Byte: r.End.Byte + 1}},
	} {
		if m.within(outside, b) {
			t.Errorf("outside range accepted: %v", outside)
		}
	}
	f, ds := json.Parse([]byte(`{"validation":{"condition":"${var.choice == \"kept\"}"}}`), "x.tf.json")
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	jb := &hcl.Block{Body: f.Body}
	m.current = &decl{block: b}
	if m.within(r, jb) {
		t.Error("JSON range attributed to the wrong variable")
	}
	m.current = &decl{block: jb}
	if !m.within(r, jb) {
		t.Error("JSON range not attributed to its current declaration")
	}
	const text = `var.settings.value`
	e := valuesExpr(t, text)
	m.sources = map[string][]byte{"x.tf": []byte(text)}
	if !m.names(e, "value") || m.names(e, "missing") {
		t.Error("source names must include the last token ending at EOF")
	}
	m.sources["x.tf"] = []byte("var.value")
	if m.names(e, "value") {
		t.Error("a range outside the file must not match")
	}
	m.current = nil
	if m.within(r, jb) {
		t.Error("unscoped JSON range matched a declaration")
	}
}

func TestReachX2DynamicRange(t *testing.T) {
	const src = `resource "fixture" "test" {
  arg = "ordinary"
  wrapper {
    attr = "ordinary"
    dynamic "nested" {
      for_each = []
      content { attr = "dynamic" }
    }
  }
  sibling { attr = "ordinary" }
}`
	b := reachx2Block(t, src).Body.(*hclsyntax.Body)
	wrapper := b.Blocks[0].Body
	content := wrapper.Blocks[0].Body.Blocks[0].Body
	for _, tc := range []struct {
		a    *hclsyntax.Attribute
		want bool
	}{
		{b.Attributes["arg"], false}, {wrapper.Attributes["attr"], false}, {content.Attributes["attr"], true}, {b.Blocks[1].Body.Attributes["attr"], false},
	} {
		if got := inDynamic(b, tc.a.Expr.Range()); got != tc.want {
			t.Errorf("%v: in dynamic = %t, want %t", tc.a.Expr.Range(), got, tc.want)
		}
	}
}

func TestReachX2DeclaredTypes(t *testing.T) {
	m := reachx2Module(t)
	reachx2Input(t, m, "list", `type = list(object({ name = string }))`)
	reachx2Input(t, m, "map", `type = map(number)`)
	invalid := reachx2Input(t, m, "invalid", `type = number`)
	invalid.invalid = true
	m.items["var.untyped"] = &decl{}
	m.items["local.empty"] = &decl{}
	m.items["local.invalid"] = &decl{expr: valuesExpr(t, `var.list`), invalid: true}
	m.items["local.list"] = &decl{expr: valuesExpr(t, `tolist(var.list)`)}
	for _, tc := range []struct {
		src string
		typ cty.Type
	}{
		{`var.map["key"]`, cty.Number}, {`var.list[0].name`, cty.String},
		{`var.missing`, cty.NilType}, {`var.invalid`, cty.NilType}, {`var.untyped`, cty.NilType},
		{`local.missing`, cty.NilType}, {`local.empty`, cty.NilType}, {`local.invalid`, cty.NilType},
		{`each.value`, cty.NilType},
	} {
		if got := m.declaredType(valuesExpr(t, tc.src), nil, 0); !got.Equals(tc.typ) {
			t.Errorf("%s: declared type %#v, want %#v", tc.src, got, tc.typ)
		}
	}
	m.current = &decl{}
	if got := m.declaredType(valuesExpr(t, `each.value`), nil, 0); got != cty.NilType {
		t.Errorf("an iteration without a block has type %#v", got)
	}
	for _, tc := range []struct {
		src string
		typ cty.Type
	}{
		{`local.list`, m.items["var.list"].exact.ElementType()},
		{`local.missing`, cty.NilType}, {`local.empty`, cty.NilType}, {`local.invalid`, cty.NilType},
		{`values(var.map, var.map)`, cty.NilType}, {`tolist(var.list...)`, cty.NilType}, {`tolist()`, cty.NilType},
	} {
		if got := m.declaredElement(valuesExpr(t, tc.src), nil, 0); !got.Equals(tc.typ) {
			t.Errorf("%s: declared element %#v, want %#v", tc.src, got, tc.typ)
		}
	}
	w := &flowWalker{m: m}
	hclsyntax.Walk(valuesExpr(t, `[for var in var.list : [for local in [var] : local]]`).(hclsyntax.Expression), w)
	if len(w.loops) != 0 || len(w.outer) != 0 {
		t.Error("a comprehension's declared type bindings escaped their scope")
	}
}

func TestReachX2OptionalOperand(t *testing.T) {
	m := reachx2Module(t)
	d := reachx2Input(t, m, "rows", `type = map(object({
  outer = optional(object({
    defaulted = optional(string, "ready")
    missing = optional(string)
  }), {})
}))`)
	m.current = &decl{block: reachx2Block(t, `resource "fixture" "test" {
  for_each = var.rows
  normal = upper(each.value.outer.missing)
  dynamic "other" {
    for_each = each.value.outer.missing == null ? [] : [1]
    content { guarded = upper(each.value.outer.missing) }
  }
}`)}
	body := m.current.block.Body.(*hclsyntax.Body)
	m.checkFlow(body.Attributes["normal"].Expr, nil)
	m.checkFlow(body.Blocks[0].Body.Blocks[0].Body.Attributes["guarded"].Expr, nil)
	m.current = nil
	m.checkFlow(valuesExpr(t, `[for item in var.rows : [upper(item.outer.defaulted), upper(item.outer.missing)]]`), nil)
	if got := m.report.Diagnostics; len(got) != 2 || got[0].Code != "TFCK_OPTIONAL_USE" || !strings.HasPrefix(got[0].Message, "each.value.outer.missing ") || got[1].Code != "TFCK_OPTIONAL_USE" || !strings.HasPrefix(got[1].Message, "item.outer.missing ") || m.possible != 0 {
		t.Errorf("optional attribute findings %+v", got)
	}
	for _, mark := range []string{"assigned", "invalid", "untyped", "blockless"} {
		copy := *d
		m.items["var.rows"] = &copy
		switch mark {
		case "assigned":
			copy.origin = "assignment"
		case "invalid":
			copy.invalid = true
		case "untyped":
			copy.optional = cty.NilType
		case "blockless":
			copy.block = nil
		}
		tr := valuesExpr(t, `var.rows`).Variables()[0]
		if c, _ := m.contract(tr, nil, 0); c.input != nil {
			t.Errorf("%s declaration supplies a symbolic optionality contract", mark)
		}
	}
}

func TestReachX2InvalidDefault(t *testing.T) {
	m := reachx2Module(t)
	m.base = &hcl.EvalContext{Functions: builtin.Scope(".")}
	reachx2Input(t, m, "other", `type = bool`)
	for _, tc := range []struct {
		cond string
		v    cty.Value
		want string
	}{
		{`var.input > 10`, cty.Zero, "does not satisfy"},
		{`var.input > 10`, cty.NumberIntVal(11), ""},
		{`var.input > 10`, cty.UnknownVal(cty.Number), ""},
		{`var.input > 10`, cty.Zero.Mark("sensitive"), ""},
		{`length(var.input) > 0`, cty.NullVal(cty.String), "fails with an error"},
		{`var.other`, cty.Zero, ""},
		{`var.input.number > 0 && var.other`, cty.ObjectVal(bindings{"number": cty.UnknownVal(cty.Number)}), ""},
		{`var.input.number > 0 && var.input.missing`, cty.ObjectVal(bindings{"number": cty.UnknownVal(cty.Number)}), ""},
	} {
		b := reachx2Block(t, fmt.Sprintf(`variable "input" {
  validation {
    condition = %s
    error_message = "The input is invalid."
  }
}`, tc.cond))
		m.report.Diagnostics = nil
		clear(m.seen)
		m.checkDefault(b, "input", tc.v, b.Body.(*hclsyntax.Body).SrcRange)
		var got []string
		for _, d := range m.report.Diagnostics {
			if d.Code == "TFCK_DEFAULT_INVALID" {
				got = append(got, d.Message)
			}
		}
		if tc.want == "" && len(got) > 0 || tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)) {
			t.Errorf("%s with %#v: got %v, want %q", tc.cond, tc.v, got, tc.want)
		}
	}
}

func TestReachX2FlowBadOperandsDoNotPanic(t *testing.T) {
	m := reachx2Module(t)
	m.base = &hcl.EvalContext{Functions: builtin.Scope(".")}
	for _, tc := range []struct {
		src string
		v   cty.Value
	}{
		{`sensitive(var.input)`, cty.True},
		{`var.input`, cty.Zero},
		{`var.input`, cty.NullVal(cty.Bool)},
	} {
		b := reachx2Block(t, `variable "input" {
  validation {
    condition = `+tc.src+`
    error_message = "Invalid input."
  }
}`)
		m.checkDefault(b, "input", tc.v, b.Body.(*hclsyntax.Body).SrcRange)
	}
	for _, src := range []string{`replace(var.text)`, `replace(var.text, var.pattern, "x")`} {
		ctx := m.base.NewChild()
		ctx.Variables = bindings{"var": cty.ObjectVal(bindings{"text": cty.UnknownVal(cty.String), "pattern": cty.NullVal(cty.String)})}
		m.checkFormat(valuesExpr(t, src).(*hclsyntax.FunctionCallExpr), ctx)
	}
}

// The verbs are those of the function itself.
func TestUnsupportedFormatVerbs(t *testing.T) {
	fn := builtin.Functions("")["format"]
	for c := byte('!'); c <= '~'; c++ {
		if c == '[' || c == '*' || c == '%' || formatFlag(c) {
			continue
		}
		verb := "%" + string(c)
		_, number := fn.Call([]cty.Value{cty.StringVal(verb), cty.NumberIntVal(1)})
		_, flag := fn.Call([]cty.Value{cty.StringVal(verb), cty.True})
		m := reachx2Module(t)
		src := "format(var.format, var.value)"
		m.sources = map[string][]byte{"x.tf": []byte(src)}
		ctx := &hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(bindings{"format": cty.StringVal(verb), "value": cty.UnknownVal(cty.String)})}, Functions: map[string]function.Function{"format": fn}}
		m.checkFormat(valuesExpr(t, src).(*hclsyntax.FunctionCallExpr), ctx)
		if got, want := len(m.report.Diagnostics) > 0, number != nil && flag != nil; got != want {
			t.Errorf("%s: reported %v, want %v", verb, got, want)
		}
	}
}

func FuzzReachX2ReplacePattern(f *testing.F) {
	for _, seed := range []string{`/[a-z]/`, `/[/`, `a[/`, `/[a`, `//`, `/`, `/a`, `a/`, "\n"} {
		f.Add(seed)
	}
	fn := builtin.Functions("")["replace"]
	f.Fuzz(func(t *testing.T, pattern string) {
		if len(pattern) > 512 {
			t.Skip()
		}
		m := reachx2Module(t)
		const src = `replace(var.subject, var.pattern, "X")`
		m.sources = map[string][]byte{"x.tf": []byte(src)}
		x := valuesExpr(t, src).(*hclsyntax.FunctionCallExpr)
		p := cty.StringVal(pattern)
		ctx := &hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(bindings{"subject": cty.UnknownVal(cty.String), "pattern": p})}, Functions: map[string]function.Function{"replace": fn}}
		_, err := fn.Call([]cty.Value{cty.StringVal("abc"), p, cty.StringVal("X")})
		m.checkFormat(x, ctx)
		got := m.report.Diagnostics
		want := err != nil
		if want && (len(got) != 1 || got[0].Code != "TFCK_EXPRESSION" || got[0].Message != "Invalid regular expression" || got[0].Range.Column != x.Args[1].Range().Start.Column) || !want && len(got) != 0 {
			t.Fatalf("pattern %q: diagnostics %+v, concrete replacement error %v", pattern, got, err)
		}
	})
}

func FuzzReachX2FormatArity(f *testing.F) {
	f.Add("sd%v", uint8(1))
	f.Add("%n", uint8(0))
	f.Add("", uint8(1))
	f.Add("s", uint8(1))
	fn := builtin.Functions("")["format"]
	f.Fuzz(func(t *testing.T, spec string, count uint8) {
		if len(spec) > 64 {
			t.Skip()
		}
		var pattern strings.Builder
		for i := range len(spec) {
			pattern.WriteString([]string{"text", "%%", "%s", "%v"}[spec[i]%4])
		}
		m := reachx2Module(t)
		n := int(count % 12)
		// At least one unknown operand prevents evaluation from settling the arity first.
		if n == 0 {
			return
		}
		x := valuesExpr(t, `format(var.pattern`+strings.Repeat(`, var.arg`, n)+`)`).(*hclsyntax.FunctionCallExpr)
		p := cty.StringVal(pattern.String())
		ctx := &hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(bindings{"pattern": p, "arg": cty.UnknownVal(cty.String)})}, Functions: map[string]function.Function{"format": fn}}
		args := []cty.Value{p}
		for range n {
			args = append(args, cty.StringVal("x"))
		}
		_, err := fn.Call(args)
		m.checkFormat(x, ctx)
		got := m.report.Diagnostics
		if err != nil && (len(got) != 1 || got[0].Code != "TFCK_EXPRESSION" || got[0].Actual != fmt.Sprint(n, " values")) || err == nil && len(got) != 0 {
			t.Fatalf("format %q with %d values: diagnostics %+v, concrete error %v", p.AsString(), n, got, err)
		}
	})
}
