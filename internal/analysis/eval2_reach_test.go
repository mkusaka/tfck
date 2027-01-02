package analysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestEval2ReachableLiterals(t *testing.T) {
	str, boolean := cty.String, cty.Bool
	funcs := builtin.Scope(t.TempDir())
	const src = `variable "gate" { type = bool }
variable "key" { type = string }
variable "mode" { type = string }
variable "lookup" { type = map(string) }
`
	f, ds := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}, base: &hcl.EvalContext{Functions: funcs}, items: map[string]*decl{}}
	for _, b := range f.Body.(*hclsyntax.Body).Blocks {
		types := map[string]cty.Type{"gate": boolean, "key": str, "mode": str, "lookup": cty.Map(str)}
		m.items["var."+b.Labels[0]] = &decl{done: true, val: cty.UnknownVal(types[b.Labels[0]]), block: &hcl.Block{Type: b.Type, Labels: b.Labels, Body: b.Body}}
	}
	m.items["local.disabled"] = &decl{done: true, val: cty.False, expr: valuesExpr(t, `false`)}
	for _, tc := range []struct {
		src, gate, witnesses, inputs string
		nulls                        int
	}{
		{`(var.gate ? "one" : "two")`, "", `"one" "two"`, "", 0},
		{`var.gate ? "one" : "two"`, "var.gate", "", "", 0},
		{`local.disabled ? "one" : "two"`, "", `"two"`, "", 0},
		{`!local.disabled ? "one" : "two"`, "", `"one"`, "", 0},
		{`var.gate ? null : -1`, "", `-1`, "", 1},
		{`(var.mode == "ok") ? var.mode : "safe"`, "", "", "", 0},
		{`(var.mode != (null)) ? var.mode : "safe"`, "", `"safe"`, "var.mode", 0},
		{`(var.gate ? { a = "one", b = "unused" } : { a = "two" }).a`, "", `"one" "two"`, "", 0},
		{`{a = "one", b = "two"}[var.key]`, "", `"one" "two"`, "", 0},
		{`{a = "one", b = "two"}[var.key]`, "var.key", "", "", 0},
		{`{a = "one", b = null}[var.key]`, "", `"one"`, "", 0},
		{`core::lookup({a = "one"}, var.key, "missing")`, "", `"missing" "one"`, "", 0},
		{`lookup({a = "one"}, "a", "unused")`, "", `"one"`, "", 0},
		{`lookup(var.lookup, "a", "missing")`, "var.lookup", "", "var.lookup.a", 0},
		{`coalesce(var.mode, null, "last")`, "", `"last"`, "var.mode", 0},
		{`try(var.lookup.a, "default")`, "", `"default"`, "", 0},
		{`try(var.mode, "unreachable")`, "", "", "", 0},
		{`try([var.mode, "unreachable"]...)`, "", "", "", 0},
	} {
		r := reach{steps: 100}
		if tc.gate != "" {
			r.gates = map[string]bool{tc.gate: true}
		}
		r.walk(m, valuesExpr(t, tc.src), nil, nil)
		var vs, ins []string
		for _, w := range r.literals {
			vs = append(vs, provider.Display(w.value))
			if w.at.Filename != "x.tf" || w.at.Start.Byte >= w.at.End.Byte {
				t.Errorf("%s: bad literal source %v", tc.src, w.at)
			}
		}
		for _, in := range r.inputs {
			ins = append(ins, in.path)
		}
		slices.Sort(vs)
		slices.Sort(ins)
		if strings.Join(vs, " ") != tc.witnesses || strings.Join(ins, " ") != tc.inputs || len(r.nulls) != tc.nulls {
			t.Errorf("%s (gate %q): literals %q, inputs %q, nulls %d; want %s / %s / %d", tc.src, tc.gate, vs, ins, len(r.nulls), tc.witnesses, tc.inputs, tc.nulls)
		}
	}
}

func TestEval2ReachabilityDiagnostics(t *testing.T) {
	const src = `var.on ? 70000 : 80`
	r := valuesExpr(t, src).Range()
	m := &module{session: &session{ctx: t.Context(), seen: map[string]bool{}, sources: map[string][]byte{"x.tf": []byte(src)}}}
	rules := []provider.Constraint{{Kind: "integer_range", Min: 1, Max: 65535}}
	for _, tc := range []struct {
		value      cty.Value
		want       cty.Type
		rejected   bool
		wantActual string
	}{
		{cty.NumberIntVal(70000), cty.Number, true, "70000"},
		{cty.StringVal("70001"), cty.Number, true, "70001"},
		{cty.StringVal("80"), cty.Number, false, ""},
		{cty.StringVal("wrong"), cty.Number, true, `"wrong"`},
		{cty.EmptyTupleVal, cty.Number, true, ""},
		{cty.EmptyTupleVal, cty.List(cty.String), false, ""},
	} {
		m.report.Diagnostics = nil
		clear(m.seen)
		clear(m.probed)
		for range 2 {
			m.reportReachable(literalReach{validationWitness: validationWitness{tc.value, r}}, tc.want, rules, false, "example_item", "port", nil, nil, nil, r)
		}
		got := m.report.Diagnostics
		if !tc.rejected {
			if len(got) != 0 {
				t.Errorf("%#v converts safely to %#v: %+v", tc.value, tc.want, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Code != "TFCK_VALUE" || got[0].Certainty != "possible" || got[0].Actual != tc.wantActual || got[0].Expected == "" || got[0].Range.File != "x.tf" || len(got[0].Related) != 1 {
			t.Errorf("%#v must produce one located possible finding, got %+v", tc.value, got)
		}
		if m.possible != 0 {
			t.Fatal("a possible validation finding changed downstream certainty")
		}
	}
}

func TestEval2NullDoesNotTaintLaterFindings(t *testing.T) {
	for _, expr := range []string{`var.list[var.index]`, `core::join(var.text, var.list)`, `var.flag ? 1 : 0`} {
		opt := snapshot(t, fmt.Sprintf(`variable "list" { type = list(string) }
variable "index" { type = number }
variable "flag" { type = bool }
variable "text" { type = string }
locals {
  first = %s
  second = 1 + "not a number"
}
`, expr))
		opt.Strict = true
		var nulls, definite int
		for _, d := range check(t, opt).Diagnostics {
			if d.Code == "TFCK_NULL_USE" && d.Certainty == "possible" && d.Range.Line == 6 {
				nulls++
			}
			if d.Code == "TFCK_EXPRESSION" && d.Certainty == "definite" && d.Range.Line == 7 {
				definite++
			}
		}
		want := 2
		if expr == `var.flag ? 1 : 0` {
			want = 1
		}
		if nulls != want || definite != 1 {
			t.Errorf("%s: got %d null warnings, %d definite errors; want %d and 1", expr, nulls, definite, want)
		}
	}
}
