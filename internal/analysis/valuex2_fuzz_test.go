package analysis

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func FuzzValueX2IndexedTraversals(f *testing.F) {
	f.Add("child", "output", "nested", uint8(0))
	f.Add("child", "output", "nested", uint8(1))
	f.Add("child", "output", "nested", uint8(2))
	f.Add("子", "名前", "é", uint8(3))
	f.Fuzz(func(t *testing.T, child, output, nested string, mode uint8) {
		for _, s := range []string{child, output, nested} {
			if len(s) > 32 || !utf8.ValidString(s) || !hclsyntax.ValidIdentifier(s) || strings.HasPrefix(s, "-") || s == "true" || s == "false" || s == "null" {
				return
			}
		}
		base := "module." + child
		suffix := "." + output + "." + nested
		key := cty.NilVal
		index, tail := "[var.index]", suffix
		switch mode % 4 {
		case 1:
			index, key = "[*]", cty.DynamicVal
		case 2:
			tail = ""
		case 3:
			index, tail, key = "[*]", "", cty.DynamicVal
		}
		e := valuesExpr(t, base+index+tail)
		r := e.Variables()[0].SourceRange()
		paths := indexedTraversals(e)
		p := paths[r]
		if len(paths) != 1 || len(p) != 1+2*boolInt(tail != "") {
			t.Fatalf("%s: expected one index plus %q; got %#v", base+index+tail, tail, paths)
		}
		step, ok := p[0].(hcl.TraverseIndex)
		if !ok || !step.Key.RawEquals(key) {
			t.Fatalf("%s: wrong index step %#v", base+index+tail, p[0])
		}
		if tail != "" {
			value := cty.StringVal("leaf")
			obj := cty.ObjectVal(bindings{output: cty.ObjectVal(bindings{nested: value})})
			got, ds := p[1:].TraverseRel(obj)
			if ds.HasErrors() || !got.RawEquals(value) {
				t.Fatalf("%s: projection does not select leaf: %#v (%s)", base+index+tail, got, ds)
			}
		}
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func FuzzValueX2FiniteBool(f *testing.F) {
	for _, src := range []string{`var.x`, `null`, `!var.x`, `var.x == null`, `var.x || !var.x`, `var.x != null || var.x == null`, `var.x == 1 || true`, `var.x == var.y || true`, `var.x == -true || true`} {
		f.Add(src, false)
		f.Add(src, true)
	}
	f.Fuzz(func(t *testing.T, src string, nonNull bool) {
		if len(src) > 192 {
			return
		}
		e, ds := hclsyntax.ParseExpression([]byte(src), "input.tf", hcl.InitialPos)
		if ds.HasErrors() {
			return
		}
		got := finiteBoolCondition(e, "x", nonNull)
		if !got.IsKnown() {
			return
		}
		for _, input := range []cty.Value{cty.True, cty.False, cty.NullVal(cty.Bool)} {
			if nonNull && input.IsNull() {
				continue
			}
			ctx := &hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(bindings{"x": input})}}
			want, ds := e.Value(ctx)
			if ds.HasErrors() || got.IsNull() || !got.Type().Equals(cty.Bool) || !got.RawEquals(want) {
				t.Fatalf("%s with %#v: inferred %#v, concrete %#v (%s)", src, input, got, want, ds)
			}
		}
	})
}
