package builtin

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// partialSamples has values that a parameter of a type accepts. They cover
// edges, and for each function a call that succeeds.
func partialSamples(t typ) []value {
	list := func(v ...value) value { return cty.ListVal(v) }
	a, b := cty.StringVal("a"), cty.StringVal("b")
	n := cty.NumberIntVal
	strs := []value{cty.ListValEmpty(str), list(a), list(a, b), list(cty.StringVal("1"))}
	switch {
	case t == str:
		var out []value
		for _, s := range []string{"", "a", "1", "10.0.0.0/24", "10.0.0.0/33", "::/0", "8000::/1", "/[/", "%d", "true", "b", "ff", "%s", "%y", "[", "(a)", "{}", "a,b\n1,2", "a,b\n1", "7d", "1h", "2024-01-01", "2024-01-01T00:00:00Z", "YYYY", "YYYY'T", "dns", "UTF-8", "UTF-99", "/w==", "***", "input.txt", "${name}", "-----BEGIN X-----"} {
			out = append(out, cty.StringVal(s))
		}
		return out
	case t == num:
		return []value{n(0), n(1), n(-1), n(2), n(8), n(16), n(32), n(33), n(62), n(99), n(129), cty.NumberFloatVal(1.5), n(-300)}
	case t == boolean:
		return []value{cty.True, cty.False}
	case t.IsListType() && t.ElementType() == boolean:
		return []value{cty.ListValEmpty(boolean), list(cty.True), list(cty.False, cty.NullVal(boolean))}
	case t.IsListType() && t.ElementType().IsListType():
		return []value{cty.ListValEmpty(cty.List(str)), list(list(a), list(b))}
	case t.IsListType():
		return strs
	case t.IsSetType():
		return []value{cty.SetValEmpty(str), cty.SetVal([]value{a}), cty.SetVal([]value{a, b})}
	case t.IsMapType() && t.ElementType().IsListType():
		return []value{cty.MapValEmpty(cty.List(str)), cty.MapVal(map[string]value{"a": list(b)}), cty.MapVal(map[string]value{"a": cty.ListValEmpty(str)})}
	case t.IsMapType():
		return []value{cty.MapValEmpty(str), cty.MapVal(map[string]value{"a": b})}
	}
	return append(strs, cty.NullVal(str), cty.StringVal(""), a, cty.StringVal("1"), n(0), n(1), cty.True, cty.ListValEmpty(num), list(n(1), n(2)), list(list(a), list(b)), cty.SetValEmpty(str), cty.SetVal([]value{a}), cty.SetVal([]value{a, b}),
		cty.MapValEmpty(str), cty.MapVal(map[string]value{"a": b}), cty.MapVal(map[string]value{"name": n(1)}), cty.EmptyTupleVal, cty.TupleVal([]value{n(1), a}), cty.EmptyObjectVal, cty.ObjectVal(map[string]value{"name": a}))
}

// TestPartialCalls compares each call in which some arguments are unknown with
// the calls that put samples in their place. An error must mean that all of
// these fail. Where all fail without an error, the samples may be too few, so
// these calls are only listed, with -v.
func TestPartialCalls(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "input.txt"), []byte(sampleTemplate), 0600); err != nil {
		t.Fatal(err)
	}
	type group struct {
		args    []value
		succeed bool
	}
	type form struct {
		value value
		text  string
	}
	functions := Functions(dir)
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range functions {
			if !yield(name) {
				return
			}
		}
	}) {
		f := functions[name]
		if name == "try" || name == "can" || name == "convert" {
			continue // They receive expressions.
		}
		params := f.Params()
		counts := []int{len(params)}
		if f.VarParam() != nil {
			counts = append(counts, len(params)+1, len(params)+2)
		}
		for _, count := range counts {
			if count == 0 {
				continue
			}
			// Each sample as it is, unknown, and unknown as from an input of type any.
			// Writing a value as text is slow, so each is written only once.
			forms := make([][][3]form, count)
			for i := range forms {
				p := f.VarParam()
				if i < len(params) {
					p = &params[i]
				}
				pool := partialSamples(p.Type)
				if name == "templatefile" && i == 0 {
					pool = []value{cty.StringVal("input.txt")} // Nothing is known about files elsewhere.
				}
				limit := len(pool)
				if count > 2 {
					limit = 13
				}
				if testing.Short() { // For each of hundreds of mutations.
					limit = 6
				}
				untyped, _ := convert.Convert(cty.DynamicVal, p.Type)
				for _, v := range pool[:min(limit, len(pool))] {
					var f [3]form
					for k, v := range []value{v, cty.UnknownVal(v.Type()), untyped} {
						f[k] = form{v, fmt.Sprintf("%#v;", v)}
					}
					forms[i] = append(forms[i], f)
				}
			}
			groups := map[string]*group{}
			args, chosen := make([]value, count), make([][3]form, count)
			var visit func(int)
			visit = func(i int) {
				if i < count {
					for _, f := range forms[i] {
						args[i], chosen[i] = f[0].value, f
						visit(i + 1)
					}
					return
				}
				_, err := f.Call(args)
				for mask := 1; mask < 2<<count; mask++ {
					if mask == 1<<count {
						continue
					}
					var key strings.Builder
					partial := slices.Clone(args)
					for i := range partial {
						f := chosen[i][0]
						if mask&(1<<i) != 0 {
							f = chosen[i][1+mask>>count]
						}
						partial[i] = f.value
						key.WriteString(f.text)
					}
					g := groups[key.String()]
					if g == nil {
						g = &group{args: partial}
						groups[key.String()] = g
					}
					g.succeed = g.succeed || err == nil
				}
			}
			visit(0)
			silent := 0
			for _, key := range slices.Sorted(func(yield func(string) bool) {
				for key := range groups {
					if !yield(key) {
						return
					}
				}
			}) {
				g := groups[key]
				_, err := f.Call(g.args)
				switch {
				case err != nil && g.succeed:
					t.Errorf("%s(%s) fails, but can succeed: %v", name, key, err)
				case err == nil && !g.succeed:
					if silent++; silent <= 6 {
						t.Logf("%s(%s) may always fail", name, key)
					}
				}
			}
			if silent > 0 {
				t.Logf("SILENT %s/%d: %d of %d", name, count, silent, len(groups))
			}
		}
	}
}

// The check changes nothing about calls that can succeed.
func TestPartialKeepsResults(t *testing.T) {
	for name := range hopeless {
		if name == "templatefile" || name == "templatestring" {
			continue // They are not in the common table.
		}
		with := base()[name]
		var samples [][]value
		for _, p := range with.Params() {
			samples = append(samples, partialSamples(p.Type))
		}
		if p := with.VarParam(); p != nil {
			samples = append(samples, partialSamples(p.Type), partialSamples(p.Type))
		}
		for i := range samples {
			for _, v := range samples[i] {
				for _, change := range []func(value) value{
					func(v value) value { return v },
					func(v value) value { return cty.UnknownVal(v.Type()) },
					func(v value) value { return cty.UnknownVal(v.Type()).RefineNotNull().Mark("sensitive") },
					func(v value) value { return v.Mark("sensitive") },
					func(value) value { return cty.DynamicVal },
				} {
					args := make([]value, len(samples))
					for j := range args {
						args[j] = samples[j][1].Mark("ephemeral")
					}
					args[i] = change(v)
					got, err := with.Call(args)
					if err != nil {
						continue
					}
					want, err := unchecked()[name].Call(args)
					if err != nil || !got.RawEquals(want) {
						t.Errorf("%s(%#v) = %#v, want %#v, %v", name, args, got, want, err)
					}
				}
			}
		}
	}
}

func TestHopelessCalls(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "input.txt"), []byte(sampleTemplate), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := &hcl.EvalContext{Functions: Functions(dir), Variables: map[string]value{
		"s": cty.UnknownVal(str), "n": cty.UnknownVal(num), "l": cty.UnknownVal(cty.List(str)), "m": cty.UnknownVal(cty.Map(str)),
		"set": cty.UnknownVal(cty.Set(str)), "any": cty.DynamicVal, "secret": cty.StringVal("7d").Mark("sensitive"), "two": cty.NumberIntVal(2).Mark("sensitive"),
	}}
	for src, fails := range map[string]bool{
		`concat(l, s)`: true, `concat(l, m)`: true, `concat(l, set)`: true, `concat(any, s)`: true, `concat(l, any, [s])`: false,
		`flatten(m)`: true, `flatten(set)`: false, `flatten(any)`: false, `contains(s, "a")`: true, `contains(set, "a")`: false, `contains(m, "a")`: true,
		`sum(s)`: true, `sum(set)`: false, `sum(m)`: true, `index(s, "a")`: true, `index(set, "a")`: true, `index(l, "a")`: false,
		`templatefile("input.txt", s)`: true, `templatefile("input.txt", m)`: false, `templatefile("input.txt", {name = s})`: false, `templatefile("input.txt", any)`: false, `templatestring(s, l)`: true, `templatestring(s, {name = "a"})`: false, `templatefile(s, {name = "a"})`: false,
		`chunklist(l, -1)`: true, `chunklist(l, 1.5)`: true, `chunklist(l, 0)`: false, `chunklist(l, n)`: false,
		`indent(-1, s)`: true, `indent(0, s)`: false, `parseint(s, 1)`: true, `parseint(s, 2)`: false, `parseint(s, 62)`: false, `parseint(s, 63)`: true, `parseint("xyz", n)`: false,
		`slice(l, 2, 1)`: true, `slice(l, 1, 1)`: false, `slice(l, -1, n)`: true, `slice(l, n, -1)`: true, `slice(l, n, 1)`: false, `slice(l, 1, two)`: false, `slice(l, 3, two)`: true,
		`timeadd(s, "7d")`: true, `timeadd(s, "168h")`: false, `timeadd("2024-01-01", s)`: true, `timeadd(s, secret)`: true, `timecmp(s, "2024-01-01")`: true, `timecmp("2024-01-01T00:00:00Z", s)`: false,
		`formatdate("YYYY'T", s)`: true, `formatdate("YYYY-MM-DD'T'hh", s)`: false, `formatdate(s, "2024-01-01")`: true,
		`textencodebase64(s, "UTF-99")`: true, `textencodebase64(s, "UTF-16LE")`: false, `textencodebase64("é", s)`: false, `textdecodebase64("***", s)`: true, `textdecodebase64("/w==", s)`: false,
		`uuidv5("bogus", s)`: true, `uuidv5("url", s)`: false, `uuidv5(s, "a")`: false,
		`cidrhost("10.0.0.0/33", n)`: true, `cidrhost("10.0.0.0/24", n)`: false, `cidrhost(s, 1.5)`: true, `cidrhost(s, 300)`: false,
		`cidrsubnet("10.0.0.0/24", 9, n)`: true, `cidrsubnet("10.0.0.0/24", 8, n)`: false, `cidrsubnet("10.0.0.0/24", -1, n)`: false, `cidrsubnet("10.0.0.0/33", n, n)`: true,
		`cidrsubnet(s, 2, 4)`: true, `cidrsubnet(s, 2, 3)`: false, `cidrsubnet(s, n, 4)`: false, `cidrsubnet("10.0.0.0/24", n, 4)`: false, `cidrsubnet(s, 128, 0)`: false, `cidrsubnet(s, 129, 0)`: true,
		`cidrsubnets(s, 1, 2, 2)`: false, `cidrsubnets(s, 1, 2, 2, 2)`: true, `cidrsubnets(s, 1, 1, n, 2)`: true, `cidrsubnets(s, 0)`: true, `cidrsubnets("10.0.0.0/24", 9, n)`: true, `cidrsubnets("10.0.0.0/24", n, 8)`: false,
	} {
		x, ds := hclsyntax.ParseExpression([]byte(src), "case.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		if _, ds := x.Value(ctx); ds.HasErrors() != fails {
			t.Errorf("%s: %v, want an error: %v", src, ds, fails)
		}
	}
}
