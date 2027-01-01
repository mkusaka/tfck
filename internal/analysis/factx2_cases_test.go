package analysis

import (
	"encoding/json"
	"fmt"
	"maps"
	"runtime"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestAssumptionsUseOnlyUnboundValidVariables(t *testing.T) {
	opt := snapshot(t, ``)
	s := &session{Options: opt.withShared(), ctx: t.Context(), rootDir: opt.Root, seen: map[string]bool{}, sources: map[string][]byte{}}
	m := s.newModule(nil, ".", "", nil)
	m.items = map[string]*decl{}
	variable := func(name, body, origin string, typ cty.Type, invalid bool) {
		m.items[name] = &decl{block: &hcl.Block{Type: "variable", Body: factx2Body(t, body)}, done: true, val: cty.UnknownVal(typ), exact: typ, origin: origin, invalid: invalid}
	}
	variable("var.flag", ``, "symbolic_input", cty.Bool, false)
	variable("var.with_default", `default = true`, "symbolic_input", cty.DynamicPseudoType, false)
	variable("var.not_flag", `default = "hello"`, "symbolic_input", cty.DynamicPseudoType, false)
	variable("var.any", ``, "symbolic_input", cty.DynamicPseudoType, false)
	variable("var.bad_default", `default = nonexistent`, "symbolic_input", cty.DynamicPseudoType, false)
	variable("var.bad", ``, "symbolic_input", cty.Bool, true)
	variable("var.supplied", ``, "input", cty.Bool, false)
	variable("output.enabled", ``, "symbolic_input", cty.Bool, false)
	m.items["var.no_block"] = &decl{done: true, val: cty.UnknownVal(cty.Bool), exact: cty.Bool, origin: "symbolic_input"}
	got := m.assumptions()
	if len(got) != 5 {
		t.Fatalf("got %+v, want four boolean cases and the defaults", got)
	}
	for i, name := range []string{"flag", "flag", "with_default", "with_default"} {
		if len(got[i].values) != 1 || !got[i].values[name].v.RawEquals(cty.BoolVal(i%2 == 0)) {
			t.Errorf("case %d: %+v", i, got[i])
		}
	}
	def := got[4].values
	if len(def) != 2 || !def["not_flag"].v.RawEquals(cty.StringVal("hello")) || !def["with_default"].v.RawEquals(cty.True) {
		t.Errorf("wrong defaults: %+v", def)
	}
	m.items = map[string]*decl{"var.any": m.items["var.any"]}
	if got := m.assumptions(); len(got) != 0 {
		t.Errorf("spurious cases: %+v", got)
	}
	m.items = map[string]*decl{}
	body := factx2Body(t, ``)
	for i := range maxAssumptions/2 + 1 {
		m.items[fmt.Sprintf("var.f%03d", i)] = &decl{block: &hcl.Block{Type: "variable", Body: body}, origin: "symbolic_input", exact: cty.Bool, val: cty.UnknownVal(cty.Bool)}
	}
	if got := len(m.assumptions()); got != maxAssumptions {
		t.Errorf("got %d cases, want cap at %d", got, maxAssumptions)
	}
}

func TestCaseGraphKeepsTransitiveDependents(t *testing.T) {
	opt := snapshot(t, `variable "n" { type = number }
variable "other" { type = number }
locals {
 b = var.n
 c = local.b
 unrelated = path.module
}
output "observed" { value = local.c }
output "independent" { value = 42 }
`)
	s := &session{Options: opt.withShared(), ctx: t.Context(), rootDir: opt.Root, seen: map[string]bool{}, sources: map[string][]byte{}}
	m := s.newModule(nil, ".", "", nil)
	if err := m.read(); err != nil {
		t.Fatal(err)
	}
	index, edges := m.declarationGraph()
	want := map[string]bool{"local.unrelated": true, "output.independent": true}
	if got := unaffectedBy(map[string]input{"n": {v: cty.Zero}, "no_such_var": {v: cty.Zero}}, index, edges); !maps.Equal(got, want) {
		t.Fatalf("unaffected: %v, want %v", got, want)
	}
	for _, src := range []string{`var["n"]`, `local["b"]`, `module[0]`, `data.sample`} {
		m.items["local.dynamic"] = &decl{expr: block2Expr(t, src)}
		if idx, ed := m.declarationGraph(); idx != nil || ed != nil {
			t.Errorf("cannot enumerate dependencies of %s", src)
		}
	}
	delete(m.items, "local.dynamic")
	m.stateBlocks = hcl.Blocks{{Type: "removed"}, {Type: "moved"}}
	if idx, _ := m.declarationGraph(); idx == nil {
		t.Error("non-import state blocks need not invalidate the graph")
	}
	m.stateBlocks = append(m.stateBlocks, &hcl.Block{Type: "import"})
	if idx, ed := m.declarationGraph(); idx != nil || ed != nil || unaffectedBy(nil, idx, ed) != nil {
		t.Error("imports require rechecking all declarations")
	}
}

func TestCaseVariableFileDoesNotSuggestDeclaredInput(t *testing.T) {
	opt := withFiles(t, snapshot(t, `variable "counting" { type = number }
variable "countin" { type = number }
`), map[string]string{"typos.tfvars": "countin = 1\ncountng = 2\n"})
	s := &session{Options: opt.withShared(), ctx: t.Context(), rootDir: opt.Root, seen: map[string]bool{}, sources: map[string][]byte{}}
	m := s.newModule(nil, ".", "", nil)
	if err := m.read(); err != nil {
		t.Fatal(err)
	}
	m.checkVariableFiles()
	ds := s.report.Diagnostics
	if len(ds) != 1 || ds[0].Range.Line != 2 || ds[0].Suggestion != "counting" || !strings.Contains(ds[0].Message, "countng") {
		t.Fatalf("wrong typo diagnostics: %+v", ds)
	}
	opt.Cases, opt.Vars = true, []string{"typos.tfvars"}
	r := check(t, opt)
	if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_INPUT" || r.Diagnostics[0].Range.Line != 2 {
		t.Errorf("the already loaded file should be diagnosed only once: %+v", r.Diagnostics)
	}
}

func TestCaseReplayDoesNotDuplicateExplainedFindings(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	opt := snapshot(t, `variable "flag" { type = bool }
resource "aws_sqs_queue" "sample" {
 name = "sample"
 delay_seconds = var.flag ? 30 : 1200
}
`)
	opt.Cases, opt.Provider = true, reg
	r := check(t, opt)
	var warnings []Diagnostic
	for _, d := range r.Diagnostics {
		if d.Severity == "warning" {
			warnings = append(warnings, d)
		}
	}
	if r.Errors != 0 || len(warnings) != 1 || warnings[0].Code != "TFCK_VALUE" || warnings[0].Range.Line != 4 || warnings[0].Actual != "1200" || strings.Contains(warnings[0].Message, ", when ") {
		t.Errorf("replay should keep one finding on the offending value: %+v", r.Diagnostics)
	}
}

func TestCaseTestRunUsesItsOwnModule(t *testing.T) {
	root := languageTree(t, map[string]string{
		"main.tf":       `output "answer" { value = 1 }`,
		"child/main.tf": `output "answer" { value = 2 }`,
		"case.tftest.hcl": `run "alternate" {
  command = plan
  module { source = "./child" }
  assert {
    condition = output.answer == 1
    error_message = "The alternate module returns a different answer."
  }
}
run "main" {
  command = plan
  assert {
    condition = output.answer == 1
    error_message = "The original module should be unchanged."
  }
}`,
	})
	r := check(t, Options{Root: root, Cases: true})
	if r.Errors != 1 || len(r.Diagnostics) != 1 {
		t.Fatalf("expected an assertion failure in the alternate module: %+v", r.Diagnostics)
	}
	d := r.Diagnostics[0]
	if d.Code != "TFCK_TEST" || d.Range.File != "case.tftest.hcl" || d.Range.Line != 5 || d.Certainty != "definite" || strings.Contains(d.Message, ", when ") {
		t.Errorf("wrong alternate-module finding: %+v", d)
	}
}

func TestStateAddressBadTraversalSegments(t *testing.T) {
	for _, tr := range []hcl.Traversal{
		{hcl.TraverseRoot{Name: "module"}, hcl.TraverseIndex{Key: cty.StringVal("m")}},
		{hcl.TraverseRoot{Name: "module"}, hcl.TraverseAttr{Name: "m.bad"}},
		{hcl.TraverseRoot{Name: "bad.type"}, hcl.TraverseAttr{Name: "instance"}},
		{hcl.TraverseRoot{Name: "resource"}, hcl.TraverseAttr{Name: "bad.type"}, hcl.TraverseAttr{Name: "instance"}},
	} {
		if a, r := parseStateAddress(tr); a != nil || r != nil {
			t.Errorf("accepted invalid address: %v", a)
		}
	}
}

func TestAddressLookupCannotDescendIntoUnresolvedShape(t *testing.T) {
	opt := snapshot(t, `module "child" { source = "./child" }
resource "terraform_data" "r" { count = 1 }
`)
	s := &session{Options: opt.withShared(), ctx: t.Context(), rootDir: opt.Root, seen: map[string]bool{}, sources: map[string][]byte{}}
	m := s.newModule(nil, ".", "", nil)
	if err := m.read(); err != nil {
		t.Fatal(err)
	}
	a := stateAddress{{"module.child", cty.NilVal}, {"terraform_data.r", cty.NilVal}}
	for _, shape := range []cty.Value{cty.NilVal, cty.DynamicVal, cty.UnknownVal(cty.Number), cty.NullVal(cty.Number), cty.StringVal("not an ordinal")} {
		m.calls = map[string]*moduleCall{"child": {shape: shape}}
		if p, d, maybe := m.lookupAddress(a, false, false); p != nil || d != nil || !maybe {
			t.Errorf("shape %v: owner %p, declaration %p, uncertain %t", shape, p, d, maybe)
		}
	}
	m.calls = nil
	m.items["module.child"].val = cty.Zero
	if p, d, maybe := m.lookupAddress(a, false, false); p != nil || d != nil || !maybe {
		t.Errorf("missing call: owner %p, declaration %p, uncertain %t", p, d, maybe)
	}
	a[0].key = cty.NumberIntVal(7)
	opt.Files["child/main.tf"] = []byte(`resource "terraform_data" "r" {}`)
	if p, d, maybe := m.lookupAddress(a, true, false); p == nil || d == nil || maybe {
		t.Errorf("config lookup ignores unrelated instance index: owner %p, declaration %p, uncertain %t", p, d, maybe)
	}
}

func TestStateMoveConflicts(t *testing.T) {
	move := func(a, b string) string { return fmt.Sprintf("moved {\n from = %s\n to = %s\n}\n", a, b) }
	for _, tc := range []struct{ name, src, want string }{
		{"missing destination", "moved { from = terraform_data.a }", "Missing to address"},
		{"same address", move("terraform_data.a[0]", "terraform_data.a[0]") + move("terraform_data.a[0]", "terraform_data.b[0]"), "Redundant move statement"},
		{"mismatched kind", move("module.old", "terraform_data.a") + move("module.old", "module.next"), "Incompatible moved addresses"},
		{"repeat whole move", strings.Repeat(move("terraform_data.a", "terraform_data.b"), 2), ""},
		{"different destinations", move("terraform_data.a", "terraform_data.b") + move("terraform_data.a", "terraform_data.c"), "Ambiguous move statements: conflicting destinations"},
		{"different sources", move("terraform_data.a", "terraform_data.c") + move("terraform_data.b", "terraform_data.c"), "Ambiguous move statements: conflicting sources"},
		{"crossing chains", move("terraform_data.a", "terraform_data.b") + move("terraform_data.c", "terraform_data.d") + move("terraform_data.a", "terraform_data.d"), "Ambiguous move statements: conflicting destinations"},
		{"instance and whole destination", move("terraform_data.a", "terraform_data.b") + move("terraform_data.c[0]", "terraform_data.b"), ""},
		{"no ephemeral removal", "removed { from = ephemeral.example_item.a }", "Invalid removed target"},
		{"removed below unavailable call", "module \"remote\" { source = \"example/sample/local\" }\nremoved { from = module.remote.terraform_data.a }", "Removed target could not be checked because its module is unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var found []string
			for _, d := range check(t, snapshot(t, tc.src)).Diagnostics {
				if d.Code == "TFCK_MOVED" || d.Code == "TFCK_REMOVED" || strings.HasPrefix(d.Message, "Removed target could not be checked") {
					found = append(found, d.Message)
				}
			}
			if strings.Join(found, "; ") != tc.want {
				t.Errorf("got %q, want %q", found, tc.want)
			}
		})
	}
}

func TestMoveCycleBound(t *testing.T) {
	s := &session{ctx: t.Context(), seen: map[string]bool{}}
	m := &module{session: s}
	moves := make([]moveStatement, 500)
	for i := range moves {
		moves[i] = moveStatement{from: stateAddress{{fmt.Sprintf("terraform_data.before%d", i), cty.NilVal}}, to: stateAddress{{fmt.Sprintf("terraform_data.after%d", i), cty.NilVal}}, toPos: hcl.Range{Filename: "main.tf", Start: hcl.Pos{Line: i + 1}}, whole: true}
	}
	m.checkMoveCycles(moves[:len(moves)-1])
	if len(s.report.Diagnostics) != 0 {
		t.Fatalf("acyclic independent moves: %+v", s.report.Diagnostics)
	}
	m.checkMoveCycles(moves)
	if ds := s.report.Diagnostics; len(ds) != 1 || ds[0].Code != "TFCK_SCOPE" || ds[0].Range.Line != 500 {
		t.Fatalf("expected one deferred finding at the budget boundary: %+v", ds)
	}
}

func TestMoveVirtualCycleIsPossible(t *testing.T) {
	child := "moved {\n from = terraform_data.a\n to = terraform_data.b\n}\nmoved {\n from = terraform_data.b\n to = terraform_data.a\n}\n"
	opt := withFiles(t, snapshot(t, `variable "n" { type = number }
module "child" {
 source = "./child"
 count = var.n
}
`), map[string]string{"child/main.tf": child})
	n := 0
	for _, d := range check(t, opt).Diagnostics {
		if d.Code == "TFCK_MOVED" && strings.Contains(d.Message, "Cyclic dependency") {
			n++
			if d.Certainty != "possible" || d.Range.File != "child/main.tf" {
				t.Errorf("cycle needs a child instance: %+v", d)
			}
		}
	}
	if n != 1 {
		t.Errorf("got %d cycle findings, want one", n)
	}
}

func TestImportInvalidEvaluatedKey(t *testing.T) {
	const src = `resource "terraform_data" "target" { count = 1 }
import {
  for_each = { k = true }
  to = terraform_data.target[each.value]
  id = "id"
}`
	for _, d := range check(t, snapshot(t, src)).Diagnostics {
		if d.Code == "TFCK_IMPORT" && d.Message == "Invalid instance key" {
			if !strings.Contains(d.Expected, "each.key or each.value") || !strings.Contains(d.Expected, "no function calls") || d.Range.Line != 4 || d.Range.Column != 30 {
				t.Fatalf("wrong key diagnostic: %+v", d)
			}
			return
		}
	}
	t.Fatal("missing invalid key diagnostic")
}

func FuzzStateJSONExpression(f *testing.F) {
	for _, src := range []string{`"module.m[each.key].terraform_data.r"`, `"escaped\n\""`, `true`, `null`, `{"k":"v"}`} {
		f.Add(src)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 1024 {
			t.Skip()
		}
		file, ds := hclsyntax.ParseConfig([]byte("x = "+`"x"`), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		e := attributes(file.Body)["x"].Expr
		if _, r, ok := jsonExpression(e); ok || r != e.Range() {
			t.Fatalf("native expression treated as JSON: %v", r)
		}
		j, ds := hcljson.ParseExpression([]byte(src), "main.tf.json")
		if ds.HasErrors() {
			return
		}
		var decoded *string
		isString := json.Unmarshal([]byte(src), &decoded) == nil && decoded != nil
		got, r, ok := jsonExpression(j)
		if ok != isString {
			t.Fatalf("got string=%t, want %t for %q", ok, isString, src)
		}
		wantRange := j.Range()
		if ok {
			wantRange.Start.Byte++
			wantRange.Start.Column++
			if want := cty.StringVal(*decoded).AsString(); got != want {
				t.Fatalf("decoded %q, want %q", got, want)
			}
		}
		if r != wantRange {
			t.Errorf("range %v, want %v", r, wantRange)
		}
	})
}
