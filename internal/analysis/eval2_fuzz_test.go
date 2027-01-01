package analysis

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/function/stdlib"
)

func FuzzEval2VariableFile(f *testing.F) {
	for _, src := range []string{`key = "new"`, `{"key":"new"}`, `key = var.not_allowed`, `x {}`, `{"key":`} {
		f.Add(src, false)
		f.Add(src, true)
	}
	f.Fuzz(func(t *testing.T, src string, json bool) {
		if len(src) > 512 {
			t.Skip()
		}
		name := "inputs.tfvars"
		if json {
			name += ".json"
		}
		m := &module{session: &session{ctx: t.Context(), Options: Options{Files: map[string][]byte{name: []byte(src)}}}}
		old := cty.StringVal("base")
		base := assumption{values: map[string]input{"key": {v: old}}, sources: map[string][]byte{}}
		got, ok := m.withVariableFile(base, name)
		if !base.values["key"].v.RawEquals(old) || len(base.values) != 1 || len(base.sources) != 0 {
			t.Fatal("loading a file changed the shared baseline")
		}
		if !ok {
			if len(got.sources) != 0 || len(got.values) != 1 || !got.values["key"].v.RawEquals(old) {
				t.Fatal("rejected file changed the assumption")
			}
			return
		}
		if raw, present := got.sources[name]; !present || string(raw) != src {
			t.Fatal("accepted file did not retain its original bytes")
		}
		for key, in := range got.values {
			if key == "key" && in.expr == nil && in.v.RawEquals(old) {
				continue
			}
			if in.expr == nil || in.r.Filename != name || in.r != in.expr.Range() || in.r.Start.Byte < 0 || in.r.End.Byte > len(src) || in.r.End.Byte < in.r.Start.Byte {
				t.Fatalf("%q has invalid source range: %v", key, in.r)
			}
			v, ds := in.expr.Value(nil)
			if ds.HasErrors() || !v.RawEquals(in.v) {
				t.Fatalf("%q does not reproduce its own source value: %s", key, ds)
			}
		}
	})
}

func FuzzEval2TraversalPath(f *testing.F) {
	for _, seed := range [][2]string{{"app", "name"}, {"名", "ñ"}, {"a1", "target-name"}, {"a", ""}} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, object, member string) {
		if len(object)+len(member) > 128 || !utf8.ValidString(object) || !utf8.ValidString(member) || !hclsyntax.ValidIdentifier(object) || !hclsyntax.ValidIdentifier(member) || cty.NormalizeString(member) != member {
			t.Skip()
		}
		prefix := "var." + object
		path := prefix + "." + member
		for _, src := range []string{path, prefix + `["` + member + `"]`} {
			e := valuesExpr(t, src)
			vars := e.Variables()
			if len(vars) != 1 || traversalPath(vars[0]) != path || !mentions(e, path) || !mentions(e, prefix) || mentions(e, path+"_other") || mentions(e, prefix+"_other") {
				t.Fatalf("%s does not identify only %s and its prefixes", src, path)
			}
		}
	})
}

func FuzzEval2ValidationDomain(f *testing.F) {
	for _, src := range []string{`var.x > -2 && 4 >= var.x`, `var.x == floor(var.x)`, `var.x == 1.1`, `var.x > 9223372036854775807`, `contains(["a", "b"], var.x)`, `var.x == "a" || "b" == var.x`, `var.x == "a" && var.x == "b"`, `var.x == var.y`} {
		f.Add(src, "b", int64(0))
	}
	funcs := map[string]function.Function{"floor": stdlib.FloorFunc, "contains": stdlib.ContainsFunc}
	f.Fuzz(func(t *testing.T, src, sample string, n int64) {
		if len(src) > 512 || len(sample) > 128 {
			t.Skip()
		}
		e, ds := hclsyntax.ParseExpression([]byte(src), "input.tf", hcl.InitialPos)
		if ds.HasErrors() {
			return
		}
		num := newDomain("var.x")
		text := newDomain("var.x")
		check := func(v cty.Value, want bool) {
			t.Helper()
			ctx := &hcl.EvalContext{Functions: funcs, Variables: bindings{"var": cty.ObjectVal(bindings{"x": v})}}
			got, ds := e.Value(ctx)
			if ds.HasErrors() || !got.RawEquals(cty.BoolVal(want)) {
				t.Fatalf("%s with %#v: inferred %t, evaluated to %#v (%s)", src, v, want, got, ds)
			}
		}
		if num.intersect(e, cty.Number) {
			for _, candidate := range []int64{n, 0, num.lower, num.upper, num.lower - 1, num.upper + 1} {
				check(cty.NumberIntVal(candidate), candidate >= num.lower && candidate <= num.upper)
			}
		}
		if text.intersect(e, cty.String) {
			for _, s := range append(sorted(text.choices), sample, "", "a", "b") {
				v := cty.StringVal(s)
				_, allowed := text.choices[v.AsString()]
				check(v, allowed)
			}
		}
	})
}

func FuzzEval2AttributeDetails(f *testing.F) {
	for _, name := range []string{"misspelled", "naïve", "名", "has-dash", "name_1", ""} {
		f.Add(name, false, false)
		f.Add(name, true, true)
	}
	f.Fuzz(func(t *testing.T, name string, relative, secret bool) {
		if len(name) > 128 || !utf8.ValidString(name) || !hclsyntax.ValidIdentifier(name) || cty.NormalizeString(name) == "present" {
			t.Skip()
		}
		v := cty.ObjectVal(bindings{"present": cty.StringVal("value")})
		if secret {
			v = v.Mark("sensitive")
		}
		src := "object." + name
		if relative {
			src = "(object)." + name
		}
		e := valuesExpr(t, src)
		ctx := &hcl.EvalContext{Variables: bindings{"object": v}}
		_, ds := e.Value(ctx)
		if len(ds) != 1 || ds[0].Summary != "Unsupported attribute" {
			t.Fatalf("missing attribute should have one diagnostic: %s", ds)
		}
		msg, details := unsupportedAttribute(ds[0], true)
		if msg != "Unsupported attribute "+name {
			t.Fatalf("diagnostic did not name the missing attribute: %q", msg)
		}
		want := "present"
		if secret {
			want = ""
		}
		if details.Expected != want || details.Actual != "" || secret && details.Suggestion != "" {
			t.Fatalf("unexpected diagnostic details: %+v", details)
		}
	})
}

func FuzzEval2ReplacePattern(f *testing.F) {
	for _, s := range []string{"//", "/[/", "[/", "/[", "/", "", "/^a+$/", "é", "/é/"} {
		f.Add(s, false)
		f.Add(s, true)
	}
	funcs := builtin.Scope(f.TempDir())
	f.Fuzz(func(t *testing.T, pattern string, secret bool) {
		if len(pattern) > 512 {
			t.Skip()
		}
		v := cty.StringVal(pattern)
		if secret {
			v = v.Mark("sensitive")
		}
		ctx := &hcl.EvalContext{Functions: funcs, Variables: bindings{"pattern": v, "subject": cty.UnknownVal(cty.String)}}
		x := valuesExpr(t, `core::replace(subject, pattern, "x")`).(*hclsyntax.FunctionCallExpr)
		m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}}
		m.checkFormat(x, ctx)
		bad := false
		if !secret && len(pattern) >= 2 && strings.HasPrefix(pattern, "/") && strings.HasSuffix(pattern, "/") {
			_, err := regexp.Compile(pattern[1 : len(pattern)-1])
			bad = err != nil
		}
		if got := len(m.report.Diagnostics); got > 1 || (got == 1) != bad {
			t.Fatalf("unexpected replace diagnostics: %+v", m.report.Diagnostics)
		}
	})
}
