package analysis

import (
	"context"
	"fmt"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestValidationDomainRejectsUnprovenInputs(t *testing.T) {
	b := &hcl.Block{Type: "variable", Body: factx2Body(t, `validation {
 condition = var.n >= 1 && var.n <= 5
 error_message = "Out of range."
}`)}
	for _, tc := range []struct {
		label, path string
		d           *decl
		supplied    bool
	}{
		{"missing", "var.n", nil, false}, {"not a variable", "local.n", &decl{block: b, done: true, val: cty.UnknownVal(cty.Number)}, false},
		{"member", "var.n.member", &decl{block: b, done: true, val: cty.UnknownVal(cty.Number)}, false},
		{"no block", "var.n", &decl{done: true, val: cty.UnknownVal(cty.Number)}, false},
		{"not evaluated", "var.n", &decl{block: b, val: cty.UnknownVal(cty.Number)}, false},
		{"invalid", "var.n", &decl{block: b, done: true, invalid: true, val: cty.UnknownVal(cty.Number)}, false},
		{"concrete", "var.n", &decl{block: b, done: true, val: cty.NumberIntVal(2)}, false},
		{"marked", "var.n", &decl{block: b, done: true, val: cty.UnknownVal(cty.Number).Mark("sensitive")}, false},
		{"supplied", "var.n", &decl{block: b, done: true, val: cty.UnknownVal(cty.Number)}, true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			m := &module{items: map[string]*decl{}, inputs: map[string]input{}}
			if tc.d != nil {
				m.items[tc.path] = tc.d
			}
			if tc.supplied {
				m.inputs["n"] = input{v: cty.UnknownVal(cty.Number)}
			}
			if got := m.refine(block2Expr(t, tc.path)); got.path != "" {
				t.Fatalf("inferred domain for %s: %+v", tc.path, got)
			}
		})
	}
	for _, src := range []string{`floor() == var.n`, `floor(var.n, 0) == var.n`, `var.n >= -var.other`, `var.n >= !true`, `var.n >= -true`, `var.n >= true`, `var.n >= null`, `var.n >= -null`, `var.n == 0.5`, `var.n > 9223372036854775807`, `var.n < -9223372036854775808`} {
		d := newDomain("var.n")
		if d.intersect(block2Expr(t, src), cty.Number) {
			t.Errorf("inferred a domain from %s: %+v", src, d)
		}
	}
	for _, src := range []string{`var.n == "${var.other}-suffix"`, `contains(["ok", "x${var.other}"],var.n)`, `contains(["ok", null], var.n)`} {
		d := newDomain("var.n")
		if d.intersect(block2Expr(t, src), cty.String) {
			t.Errorf("inferred a string domain from %s", src)
		}
	}
}

func factx2Body(t testing.TB, src string) hcl.Body {
	t.Helper()
	f, ds := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	return f.Body
}

func TestValidationWitnessSpans(t *testing.T) {
	d := newDomain("var.n")
	e := block2Expr(t, `var.n == 7`)
	if !d.intersect(e, cty.Number) {
		t.Fatal("did not recognize equality")
	}
	for _, d := range []scalarDomain{d, {path: d.path, lower: 7, upper: 7, lowerAt: e.Range()}, {path: d.path, lower: 7, upper: 7, upperAt: e.Range()}} {
		witnesses := d.witnesses()
		if len(witnesses) != 1 || !witnesses[0].value.RawEquals(cty.NumberIntVal(7)) || witnesses[0].at != e.Range() {
			t.Errorf("wrong witnesses: %+v", witnesses)
		}
	}
	num := provider.Constraint{Kind: "integer_range", Min: 1, Max: 5}
	str := provider.Constraint{Kind: "enum", Values: []string{"ok"}}
	folded := str
	folded.IgnoreCase = true
	enum := newDomain("var.n")
	if !enum.intersect(block2Expr(t, `var.n == "OK" || var.n == "unexpected"`), cty.String) {
		t.Fatal("did not recognize literal enum validation")
	}
	if got := enum.catalogMismatch([]provider.Constraint{folded}); !got.value.RawEquals(cty.StringVal("unexpected")) {
		t.Errorf("case folding should accept OK but not unexpected: %+v", got)
	}
	for _, tc := range []struct {
		code string
		want string
	}{
		{"TFCK_RANGE", num.Expectation("")}, {"TFCK_ENUM", str.Expectation("")}, {"TFCK_OTHER", ""},
	} {
		for _, rules := range [][]provider.Constraint{{{Kind: "other"}, num, str}, {str, num}} {
			if got := catalogExpectation(rules, tc.code); got != tc.want {
				t.Errorf("%s: got %q, want %q", tc.code, got, tc.want)
			}
		}
	}
	s := &session{ctx: t.Context(), seen: map[string]bool{}}
	s.possible = 2
	m := &module{session: s}
	m.compareDomain(d, []provider.Constraint{num}, "example_item", "n", nil, nil, nil, false)
	if m.possible != 2 || len(s.report.Diagnostics) != 1 || s.report.Diagnostics[0].Certainty != "possible" || s.report.Diagnostics[0].Severity != "warning" {
		t.Fatalf("state %d, findings %+v", m.possible, s.report.Diagnostics)
	}
}

func TestValidationChecksOnlyEligibleRootDomains(t *testing.T) {
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	const src = `variable "delay" {
 type = number
 validation {
   condition = var.delay >= %d && var.delay <= 1200
   error_message = "Delay must be in range."
 }
}
`
	resource := provider.ResourceKey("registry.terraform.io/hashicorp/aws", "aws_sqs_queue")
	for _, mode := range []string{"root", "child", "concrete", "canceled", "no argument", "empty domain"} {
		t.Run(mode, func(t *testing.T) {
			lower := 0
			if mode == "empty domain" {
				lower = 1300
			}
			opt := snapshot(t, fmt.Sprintf(src, lower))
			opt.Provider = reg
			m := factx2Module(t, opt)
			v := m.resolve("var.delay")
			args := hcl.Attributes{"delay_seconds": {Expr: block2Expr(t, "var.delay")}}
			switch mode {
			case "child":
				m.parent = &module{}
			case "concrete":
				m.Concrete = true
			case "canceled":
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				m.ctx = ctx
			case "no argument":
				args = nil
			}
			m.checkValidation(resource, args, bindings{"delay_seconds": v}, nil, nil)
			var found int
			for _, d := range m.report.Diagnostics {
				if d.Code == "TFCK_RANGE" {
					found++
					if d.Certainty != "possible" || d.Range.Line != 4 {
						t.Errorf("wrong witness location or certainty: %+v", d)
					}
				}
			}
			if (found == 1) != (mode == "root") || found > 1 {
				t.Fatalf("wrong validation findings for %s: %+v", mode, m.report.Diagnostics)
			}
		})
	}
}

func TestValidationProbeKeepsWitnessIdentity(t *testing.T) {
	m := factx2Module(t, snapshot(t, ``))
	at := block2Expr(t, `var.n`).Range()
	d := newDomain("var.n")
	d.choices, d.choicesAt = map[string]hcl.Range{"unsafe-a": at, "unsafe-b": at}, at
	rules := []provider.Constraint{{Kind: "enum", Values: []string{"safe"}}}
	m.compareDomain(d, rules, "example_item", "choice", nil, nil, nil, true)
	for choice := range d.choices {
		if !m.probed[probeKey{"example_item", "choice", choice, at}] {
			t.Errorf("lost witness %q", choice)
		}
	}
	if len(m.probed) != 2 || len(m.report.Diagnostics) != 1 || m.report.Diagnostics[0].Code != "TFCK_ENUM" || m.possible != 0 {
		t.Fatalf("catalog should still report when a probe cannot confirm: probes=%v findings=%+v", m.probed, m.report.Diagnostics)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m.ctx, m.probed = ctx, nil
	m.compareDomain(d, rules, "example_item", "choice", nil, nil, nil, true)
	if len(m.probed) != 0 || m.possible != 0 {
		t.Errorf("canceled probe still ran: %v", m.probed)
	}
}

func TestIntegerDomainMatchesExpression(t *testing.T) {
	for i, op := range []string{"<", "<=", ">", ">=", "=="} {
		for k := -2; k <= 2; k++ {
			for _, src := range []string{fmt.Sprintf("var.n %s %d", op, k), fmt.Sprintf("%d %s var.n", k, op)} {
				e := block2Expr(t, src)
				d := newDomain("var.n")
				if !d.intersect(e, cty.Number) {
					t.Fatalf("did not recognize %s", src)
				}
				for n := -3; n <= 3; n++ {
					v, ds := e.Value(&hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(bindings{"n": cty.NumberIntVal(int64(n))})}})
					if ds.HasErrors() {
						t.Fatal(ds)
					}
					if want := v.True(); (d.lower <= int64(n) && int64(n) <= d.upper) != want {
						t.Fatalf("operator %d: %s at %d: [%d,%d], accepted=%t", i, src, n, d.lower, d.upper, want)
					}
				}
			}
		}
	}
}
