package analysis

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/zclconf/go-cty/cty"
)

func reachx2Module(t *testing.T) *module {
	t.Helper()
	return &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared(), seen: map[string]bool{}}, items: map[string]*decl{}}
}

func reachx2Block(t *testing.T, src string) *hcl.Block {
	t.Helper()
	f, ds := hclsyntax.ParseConfig([]byte(src), "x.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	b := f.Body.(*hclsyntax.Body).Blocks[0]
	return &hcl.Block{Type: b.Type, Labels: b.Labels, Body: b.Body}
}

func TestReachX2ExpansionProjection(t *testing.T) {
	m := reachx2Module(t)
	m.Provider = marksSchema(t)
	m.items["aws_db_instance.db"] = &decl{block: reachx2Block(t, `resource "aws_db_instance" "db" {}`)}
	for mask := range 8 {
		var rows, entries []string
		for i := range 3 {
			expr := `"ready"`
			if mask&(1<<i) != 0 {
				expr = `aws_db_instance.db.arn`
			}
			row := "{ payload = " + expr + " }"
			rows = append(rows, row)
			entries = append(entries, fmt.Sprintf("k%d = %s", i, row))
		}
		tuple := "[" + strings.Join(rows, ",") + "]"
		object := "{" + strings.Join(entries, ",") + "}"
		for i := range 3 {
			for _, src := range []string{
				fmt.Sprintf(`(%s)[%d].payload`, tuple, i),
				fmt.Sprintf(`((%s)[*].payload)[%d]`, tuple, i),
				fmt.Sprintf(`(%s)["k%d"].payload`, object, i),
				fmt.Sprintf(`(%s).k%d.payload`, object, i),
			} {
				w := expansionWalkBudget
				got := w.expr(m, valuesExpr(t, src), nil, false, nil)
				want := expansionPlan
				if mask&(1<<i) != 0 {
					want = expansionApply
				}
				// A splat may conservatively inspect all elements rather than a single slot.
				if strings.Contains(src, "[*]") && mask != 0 {
					if got == expansionPlan && want == expansionApply {
						t.Errorf("%s proved a computed element plan-known", src)
					}
				} else if got != want {
					t.Errorf("%s: got %v, want %v", src, got, want)
				}
			}
		}
		for _, src := range []string{`keys(` + object + `)`, `length(` + tuple + `)`, `length((` + tuple + `)[*].payload)`} {
			w := expansionWalkBudget
			if got := w.expr(m, valuesExpr(t, src), nil, false, nil); got != expansionPlan {
				t.Errorf("%s: fixed shape depends on payloads (%v)", src, got)
			}
		}
	}
}

func TestReachX2ExpansionRejectsUnprovenReferences(t *testing.T) {
	m := reachx2Module(t)
	m.Provider = marksSchema(t)
	resource := reachx2Block(t, `resource "aws_db_instance" "db" {}`)
	m.items["var.number"] = &decl{done: true, val: cty.Zero}
	m.items["var.null"] = &decl{done: true, val: cty.NullVal(cty.Bool)}
	m.items["local.partial"] = &decl{val: cty.False}
	m.items["local.secret"] = &decl{done: true, val: cty.False.Mark("sensitive")}
	m.items["local.active"] = &decl{done: true, active: true, val: cty.False}
	m.items["aws_db_instance.db"] = &decl{block: resource}
	m.items["aws_db_instance.pending"] = &decl{block: resource, deferred: true}
	m.items["aws_db_instance.incomplete"] = &decl{}
	m.items["ephemeral.example"] = &decl{block: reachx2Block(t, `ephemeral "example" "id" { value = "not a plan key" }`)}
	m.items["module.missing"] = &decl{block: reachx2Block(t, `module "missing" { source = "./example" }`)}
	m.items["module.empty"] = m.items["module.missing"]
	m.items["module.child"] = m.items["module.missing"]
	m.calls = map[string]*moduleCall{"empty": {}, "child": {instances: []*module{reachx2Module(t)}}}
	m.calls["child"].instances[0].items["output.active"] = &decl{active: true, block: reachx2Block(t, `output "active" { value = 1 }`)}
	for _, tc := range []struct {
		src  string
		want expansionDependency
	}{
		{`path.module`, expansionPlan},
		{`ephemeral.example.value`, expansionUnknown},
		{`var`, expansionUnknown},
		{`var.missing`, expansionUnknown},
		{`local.active`, expansionUnknown},
		{`aws_db_instance.absent.arn`, expansionUnknown},
		{`aws_db_instance.pending.arn`, expansionUnknown},
		{`aws_db_instance.incomplete.arn`, expansionUnknown},
		{`aws_db_instance.db`, expansionUnknown},
		{`keys(module.missing)`, expansionUnknown},
		{`module.missing.output`, expansionUnknown},
		{`module.empty.output`, expansionUnknown},
		{`module.child.absent`, expansionUnknown},
		{`module.child.active`, expansionUnknown},
		{`2 ? "text" : aws_db_instance.db.arn`, expansionApply},
		{`var.number ? "text" : aws_db_instance.db.arn`, expansionApply},
		{`var.null ? aws_db_instance.db.arn : "text"`, expansionApply},
		{`null ? aws_db_instance.db.arn : "text"`, expansionApply},
		{`local.partial ? aws_db_instance.db.arn : "text"`, expansionUnknown},
		{`local.secret ? aws_db_instance.db.arn : "text"`, expansionApply},
		{`local.missing ? aws_db_instance.db.arn : "text"`, expansionUnknown},
		{`[for local in [true] : local.partial ? aws_db_instance.db.arn : "text"]`, expansionApply},
		{`([aws_db_instance.db.arn, "ready"])[18446744073709551616]`, expansionUnknown},
		{`({a = aws_db_instance.db.arn, a = "last"}).a`, expansionPlan},
		{`({a = "ready", b = aws_db_instance.db.arn}).missing`, expansionUnknown},
		{`length([ [aws_db_instance.db.arn] ]...)`, expansionUnknown},
		{`length([aws_db_instance.db.arn], [])`, expansionUnknown},
	} {
		w := expansionWalkBudget
		if got := w.expr(m, valuesExpr(t, tc.src), nil, false, nil); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.src, got, tc.want)
		}
	}
	w := expansionWalk{steps: 1}
	if w.expr(m, valuesExpr(t, `path.module`), nil, false, nil) != expansionPlan || w.expr(m, valuesExpr(t, `path.module`), nil, false, nil) != expansionUnknown {
		t.Error("the last permitted step must resolve, but work must stop afterward")
	}
	w = expansionWalkBudget
	if w.expr(m, nil, nil, false, nil) != expansionUnknown {
		t.Error("a missing expression is not plan-known")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m.ctx = ctx
	if w.expr(m, valuesExpr(t, `path.module`), nil, false, nil) != expansionUnknown {
		t.Error("a canceled walk must not prove a result")
	}
}

func TestReachX2DataDependency(t *testing.T) {
	m := reachx2Module(t)
	plan := reachx2Block(t, `data "fixture" "ready" { name = "ready" }`)
	m.items["data.fixture.ready"] = &decl{block: plan}
	m.items["data.fixture.blockless"] = &decl{}
	m.items["data.fixture.deferred"] = &decl{block: plan, deferred: true}
	m.items["data.fixture.invalid"] = &decl{block: plan, invalid: true}
	m.items["data.fixture.active"] = &decl{block: plan, active: true}
	f, ds := json.Parse([]byte(`{"name":"ready"}`), "data.tf.json")
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	m.items["data.fixture.json"] = &decl{block: &hcl.Block{Type: "data", Body: f.Body}}
	for _, tc := range []struct {
		src  string
		want expansionDependency
	}{
		{`data.fixture.ready`, expansionPlan},
		{`data.fixture.missing.name`, expansionUnknown},
		{`data.fixture.blockless.name`, expansionUnknown},
		{`data.fixture.deferred.name`, expansionUnknown},
		{`data.fixture.invalid.name`, expansionUnknown},
		{`data.fixture.active.name`, expansionUnknown},
		{`data.fixture.json.name`, expansionUnknown},
	} {
		w := expansionWalkBudget
		if got := w.expr(m, valuesExpr(t, tc.src), nil, false, nil); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.src, got, tc.want)
		}
	}
	for _, tc := range []struct {
		caller string
		want   expansionDependency
	}{
		{"module \"child\" { source = \"./child\" }", expansionPlan},
		{"module \"child\" {\n source = \"./child\"\n depends_on = [terraform_data.upstream]\n}", expansionUnknown},
	} {
		child := reachx2Module(t)
		child.parent, child.caller = m, &decl{block: reachx2Block(t, tc.caller)}
		child.items["data.fixture.ready"] = &decl{block: plan}
		w := expansionWalkBudget
		if got := w.expr(child, valuesExpr(t, `data.fixture.ready.name`), nil, false, nil); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.caller, got, tc.want)
		}
	}
}

func TestReachX2ComputedShape(t *testing.T) {
	const schema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"resource_schemas":{"example_item":{"block":{"attributes":{
  "object":{"type":["object",{"child":["map","string"]}],"computed":true},
  "tuple":{"type":["tuple",["string","number"]],"computed":true},
  "map":{"type":["map","string"],"computed":true},
  "planned":{"type":"string","computed":true}
}}}}}}}`
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(schema), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := provider.Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	reg.WithSource(provider.SourceFacts{Types: map[string]source.Facts{
		provider.ResourceKey("registry.terraform.io/hashicorp/example", "example_item"): {Planned: []string{"planned"}},
	}})
	m := reachx2Module(t)
	m.Provider = reg
	m.items["example_item.test"] = &decl{block: reachx2Block(t, `resource "example_item" "test" {}`)}
	for _, tc := range []struct {
		src  string
		want expansionDependency
	}{
		{`keys(example_item.test.object)`, expansionPlan},
		{`length(example_item.test.tuple)`, expansionPlan},
		{`keys(example_item.test.object.child)`, expansionApply},
		{`length(example_item.test.map)`, expansionApply},
		{`example_item.test.object`, expansionApply},
		{`example_item.test.tuple`, expansionApply},
		{`keys((([{value = {child = example_item.test.map}}])[*].value)[0].child)`, expansionApply},
		{`keys((([{value = {child = example_item.test.map}}])[*].value)[0])`, expansionPlan},
	} {
		w := expansionWalkBudget
		if got := w.expr(m, valuesExpr(t, tc.src), nil, false, nil); got != tc.want {
			t.Errorf("%s: dependency %v, want %v", tc.src, got, tc.want)
		}
	}
	w := expansionWalkBudget
	if got := w.expr(m, valuesExpr(t, `example_item.test.planned`), nil, false, nil); got == expansionApply {
		t.Error("a provider field documented as plan-known must not be classified apply-only")
	}
	at := valuesExpr(t, `example_item.test.map`).Range()
	m.applyKeys("Keys can depend on apply.", at)
	if got := m.report.Diagnostics; len(got) != 1 || got[0].Code != "TFCK_APPLY_KEYS" || got[0].Certainty != "possible" || m.possible != 0 {
		t.Errorf("unexpected apply-keys findings %+v, possible = %d", got, m.possible)
	}
}

func TestReachX2CountAndKeyProof(t *testing.T) {
	m := reachx2Module(t)
	for _, v := range []cty.Value{cty.StringVal("1"), cty.NullVal(cty.Number), cty.UnknownVal(cty.Number), cty.Zero.Mark("sensitive")} {
		if nonnegativeInteger(v) {
			t.Errorf("proved %#v is a known unmarked nonnegative integer", v)
		}
		if !v.IsMarked() {
			w := expansionWalkBudget
			if w.count(m, valuesExpr(t, `var.unknown`), v) {
				t.Errorf("proved count from %#v", v)
			}
		}
	}
	m.items["local.cached"] = &decl{done: true, val: cty.Zero}
	m.items["local.invalid"] = &decl{done: true, invalid: true, val: cty.Zero}
	m.items["local.active"] = &decl{done: true, active: true, val: cty.Zero}
	m.items["var.n"] = &decl{done: true, origin: "assignment", val: cty.UnknownVal(cty.Number)}
	m.items["var.text"] = &decl{done: true, origin: "assignment", val: cty.UnknownVal(cty.String)}
	m.items["var.nonassignment"] = &decl{done: true, val: cty.UnknownVal(cty.Number)}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"local.cached", true}, {"local.invalid", false}, {"local.active", false}, {"var.n", true}, {"var.text", false}, {"var.nonassignment", false},
	} {
		m.parent = reachx2Module(t)
		m.inputs = map[string]input{strings.TrimPrefix(tc.name, "var."): {expr: valuesExpr(t, `length(var.items)`)}}
		w := expansionWalkBudget
		if got := w.integer(m, valuesExpr(t, tc.name)); got != tc.want {
			t.Errorf("%s: got integer proof %t, want %t", tc.name, got, tc.want)
		}
	}
	m.parent = nil
	w := expansionWalkBudget
	if w.integer(m, valuesExpr(t, `var.n`)) {
		t.Error("an assignment without an upstream expression does not prove count")
	}
	m.items["local.keys"] = &decl{done: true, invalid: true, expr: valuesExpr(t, `keys(var.map)`)}
	m.items["var.object"] = &decl{done: true, val: cty.EmptyObjectVal}
	m.items["var.tuple"] = &decl{done: true, val: cty.EmptyTupleVal}
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`local.missing`, false}, {`local.keys`, false},
		{`[for k, v in var.object : 0]`, false},
		{`[for k, v in var.object : k.field]`, false},
		{`[for k, v in var.object : k]`, true},
		{`[for k, v in var.tuple : k]`, true},
		{`[for v in var.tuple : v]`, false},
	} {
		if got := expansionNonNullElements(m, valuesExpr(t, tc.src), 0); got != tc.want {
			t.Errorf("%s: non-null elements proof %t, want %t", tc.src, got, tc.want)
		}
	}
}
