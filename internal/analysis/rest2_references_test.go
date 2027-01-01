package analysis

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestRest2StaticResourcePaths(t *testing.T) {
	root := languageTree(t, map[string]string{"schema.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/ex":{"resource_schemas":{"ex_db":{"block":{"attributes":{"name":{"type":"string","optional":true},"settings":{"type":["object",{"ok":"string"}],"optional":true}}}}},"data_source_schemas":{"ex_db":{"block":{"attributes":{"name":{"type":"string","optional":true}}}}}}}}`})
	reg, err := provider.Load(filepath.Join(root, "schema.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	m := rest2Module(t, Options{Provider: reg})
	m.items = map[string]*decl{}
	body := rest2Body(t, "main.tf", `resource "ex_db" "one" {}
resource "ex_db" "many" { count = 2 }
resource "ex_db" "each" { for_each = { a = 1 } }
data "ex_db" "one" {}
data "ex_db" "deferred" {}
`)
	for _, kind := range []string{"resource", "data"} {
		for _, b := range rest2Blocks(body, kind) {
			key := strings.Join(b.Labels, ".")
			if kind == "data" {
				key = "data." + key
			}
			m.items[key] = &decl{block: b, deferred: b.Labels[1] == "deferred"}
		}
	}
	m.items["ex_db.no_block"] = &decl{}
	m.checkObjectReferences(valuesExpr(t, "ex_db.one.typo"), bindings{"ex_db": cty.DynamicVal})
	if len(m.static) != 0 {
		t.Fatalf("shadowed resource checked: %+v", m.static)
	}
	for _, tc := range []struct{ expr, code, detail string }{
		{`[indexed[key], missing]`, "TFCK_REFERENCE", `"missing"`},
		{`[ex_db, ex_db.one[key].typo]`, "TFCK_EXPRESSION", "name"},
		{`ex_db.one[key].typo`, "TFCK_EXPRESSION", "name"},
		{`ex_db.one[0].typo`, "TFCK_REFERENCE", "ex_db.one"},
		{`ex_db.each.typo`, "TFCK_REFERENCE", "ex_db.each[KEY].typo"},
		{`ex_db.many.name.typo`, "TFCK_REFERENCE", "ex_db.many[0].name"},
		{`ex_db.many[*].typo`, "TFCK_EXPRESSION", "name"},
		{`ex_db.one["typo"]`, "TFCK_REFERENCE", "ex_db.one"},
		{`ex_db.one.settings["ok"]`, "", ""},
		{`ex_db.one.name[0].typo`, "", ""},
		{`data.ex_db.one.typo`, "TFCK_EXPRESSION", "name"},
		{`data.ex_db.deferred.typo`, "", ""},
		{`ex_db.no_block.typo`, "", ""},
		{`scope`, "", ""},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			m.static = nil
			m.checkObjectReferences(valuesExpr(t, tc.expr), bindings{"key": cty.DynamicVal, "scope": cty.DynamicVal})
			if tc.expr == `[ex_db, ex_db.one[key].typo]` {
				if len(m.static) != 2 || m.static[0].code != "TFCK_REFERENCE" {
					t.Fatalf("bare resource type not diagnosed: %+v", m.static)
				}
				m.static = m.static[1:]
			}
			if tc.code == "" {
				if len(m.static) != 0 {
					t.Fatalf("extra findings: %+v", m.static)
				}
				return
			}
			if len(m.static) != 1 || m.static[0].code != tc.code || !slices.Contains(strings.Split(m.static[0].details.Expected, ", "), tc.detail) && m.static[0].details.Suggestion != tc.detail {
				t.Fatalf("want %s (%s), got %+v", tc.code, tc.detail, m.static)
			}
		})
	}
}

func TestRest2StaticFindingMerge(t *testing.T) {
	m := rest2Module(t, Options{})
	const name = "main.tf"
	m.sources[name] = []byte("012345678901234567890\n012345678901234567890\n")
	at := func(start, end int) hcl.Range {
		return hcl.Range{Filename: name, Start: hcl.Pos{Line: 1, Byte: start}, End: hcl.Pos{Line: 1, Byte: end}}
	}
	m.add("TFCK_EXPRESSION", "error", "evaluation failed", at(8, 11))
	m.address, m.possible, m.validating = "caller", 2, true
	for i, r := range []hcl.Range{at(3, 6), at(6, 9), at(9, 10), at(10, 12), at(14, 15)} {
		level, msg := "warning", "latent call problem"
		if i == 0 {
			level, msg = "error", "independent reference error"
		}
		m.addStatic(staticFinding{level: level, code: "TFCK_EXPRESSION", message: msg, address: "output.result", at: r})
	}
	m.reportStatic()
	got := m.report.Diagnostics
	if len(got) != 3 || got[1].Address != "output.result" || got[1].Certainty != "definite" || got[1].Message != "independent reference error" || got[2].Severity != "warning" || got[2].Range.Column != 15 || !m.misused["main.tf:1"] || len(m.static) != 0 || m.address != "caller" || !m.validating || m.possible != 2 {
		t.Errorf("merged diagnostics or leaked context: %+v; misuse=%v static=%v address=%q possible=%d validating=%t", got, m.misused, m.static, m.address, m.possible, m.validating)
	}
	m = rest2Module(t, Options{})
	m.sources[name] = []byte("012345678901234567890\n012345678901234567890\n")
	end := at(10, 24)
	end.End.Line = 2
	m.add("TFCK_EXPRESSION", "error", "multiline failure", end)
	m.addStatic(staticFinding{level: "warning", code: "TFCK_EXPRESSION", message: "covered", at: at(14, 17)})
	m.addStatic(staticFinding{level: "error", code: "TFCK_REFERENCE", message: "uncovered", at: hcl.Range{Filename: "other.tf", Start: hcl.InitialPos, End: hcl.InitialPos}})
	m.reportStatic()
	if n := len(m.report.Diagnostics); n != 2 || len(m.misused) != 0 || !slices.ContainsFunc(m.report.Diagnostics, func(d Diagnostic) bool { return d.Message == "uncovered" }) {
		t.Errorf("multiline error hid independent finding or marked a non-call error: %+v; misuse=%v", m.report.Diagnostics, m.misused)
	}
}

func TestRest2StaticCallSuggestion(t *testing.T) {
	m := rest2Module(t, Options{})
	m.checkCalls(valuesExpr(t, `try(uppper("x"), "ok")`))
	if len(m.static) != 1 || m.static[0].level != "warning" || m.static[0].details.Suggestion != "upper" || m.static[0].details.Expected != "" {
		t.Errorf("latent function typo: %+v", m.static)
	}
}

func TestRest2ValidationState(t *testing.T) {
	m := rest2Module(t, Options{Trace: true, Provider: rest2Registry(t)})
	b := rest2Blocks(rest2Body(t, "main.tf", `resource "terraform_data" "none" { input = 1 }`), "resource")[0]
	d := &decl{block: b, eachType: cty.Number, deps: map[string]bool{}}
	m.current = d
	m.validateBody("terraform_data.none", b, attributes(b.Body), b.Body, nil)
	if !m.Trace || m.validating || d.virtual || !d.eachType.Equals(cty.Number) || m.budget != 50000 {
		t.Errorf("static resource validation left state behind: trace=%t validating=%t virtual=%t each=%v budget=%d", m.Trace, m.validating, d.virtual, d.eachType, m.budget)
	}
	m.current = nil
	opt := snapshot(t, `variable "x" {
  type = string
  default = "concrete"
}
locals { k = 1 }
`)
	m = rest2Module(t, opt)
	if err := m.read(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		expr  string
		scope bindings
		want  cty.Value
	}{
		{"var.x", nil, cty.UnknownVal(cty.String)},
		{"var.x", bindings{"var": cty.ObjectVal(map[string]cty.Value{"x": cty.True})}, cty.True},
		{"local.k", nil, cty.NumberIntVal(1)},
		{"local.missing", nil, cty.DynamicVal},
	} {
		if got := m.validationValue(valuesExpr(t, tc.expr), tc.scope); !got.RawEquals(tc.want) {
			t.Errorf("validate %s = %v; want %v", tc.expr, got, tc.want)
		}
	}
	if got := rest2Diagnostics(m, "TFCK_REFERENCE"); len(got) != 1 || !strings.Contains(got[0].Message, "local.missing") {
		t.Errorf("validation hid an undeclared local: %+v", m.report.Diagnostics)
	}
	if m.constantLocal("local.missing") || !m.constantLocal("local.k") || !m.constantLocal("local.k") {
		t.Error("constant locals changed when read twice or when absent")
	}
	m.validationValue(valuesExpr(t, `{"key" = 1, "key" = 2}`), nil)
	if len(rest2Diagnostics(m, "TFCK_DUPLICATE_KEY")) != 1 {
		t.Errorf("static validation missed a duplicate key: %+v", m.report.Diagnostics)
	}
}
