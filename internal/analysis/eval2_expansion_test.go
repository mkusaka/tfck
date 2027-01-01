package analysis

import (
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func TestEval2ExpansionDependencies(t *testing.T) {
	const src = `resource "aws_db_instance" "db" {}
resource "aws_db_instance" "by_key" {
  for_each = { plain = "ready" }
  password = each.key
}
resource "aws_db_instance" "by_value" {
  for_each = { one = aws_db_instance.db.arn }
  password = each.value
}
resource "aws_db_instance" "by_count" {
  count = aws_db_instance.db.arn != "" ? 1 : 0
  password = tostring(count.index)
}
data "aws_fixture" "ordinary" { provider = aws.alias }
data "aws_fixture" "managed" { arn = aws_db_instance.by_key["plain"].password }
data "aws_fixture" "explicit" { depends_on = [aws_db_instance.db] }
`
	f, ds := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	m := &module{session: &session{ctx: t.Context(), Options: (Options{Provider: marksSchema(t)}).withShared()}, items: map[string]*decl{
		"var.key":       {done: true, val: cty.UnknownVal(cty.String)},
		"var.enabled":   {done: true, val: cty.UnknownVal(cty.Bool)},
		"local.off":     {done: true, val: cty.False},
		"local.invalid": {done: true, invalid: true, val: cty.False},
	}}
	for _, block := range f.Body.(*hclsyntax.Body).Blocks {
		key := block.Labels[0] + "." + block.Labels[1]
		if block.Type == "data" {
			key = "data." + key
		}
		m.items[key] = &decl{done: true, block: &hcl.Block{Type: block.Type, Labels: block.Labels, Body: block.Body}}
	}
	for _, tc := range []struct {
		src  string
		keys bool
		want expansionDependency
	}{
		{`aws_db_instance.db.arn`, false, expansionApply},
		{`terraform.workspace`, false, expansionPlan},
		{`keys(aws_db_instance.db)`, true, expansionPlan},
		{`aws_db_instance.by_key["plain"].password`, false, expansionPlan},
		{`aws_db_instance.by_value["one"].password`, false, expansionApply},
		{`aws_db_instance.by_count[0].password`, false, expansionApply},
		{`aws_db_instance.by_count`, true, expansionApply},
		{`aws_db_instance.by_count`, false, expansionUnknown},
		{`data.aws_fixture.ordinary.arn`, false, expansionPlan},
		{`data.aws_fixture.managed.arn`, false, expansionUnknown},
		{`data.aws_fixture.explicit.arn`, false, expansionUnknown},
		{`{ plain = aws_db_instance.db.arn }`, true, expansionPlan},
		{`{ (aws_db_instance.db.arn) = "plain" }`, true, expansionApply},
		{`({other = aws_db_instance.db.arn, plain = "ok"}).plain`, false, expansionPlan},
		{`({plain = "ok", other = aws_db_instance.db.arn})[var.key]`, false, expansionApply},
		{`[for x in [aws_db_instance.db.arn] : x if false]`, true, expansionPlan},
		{`[for x in [aws_db_instance.db.arn] : x if true]`, false, expansionApply},
		{`[for x in [aws_db_instance.db.arn] : [for y in [1] : x]]`, false, expansionApply},
		{`[for x in [aws_db_instance.db.arn] : [for x in [1] : x]]`, false, expansionPlan},
		{`[for k, x in {one = aws_db_instance.db.arn} : k]`, false, expansionPlan},
		{`["known", aws_db_instance.db.arn][var.key]`, false, expansionApply},
		{`([aws_db_instance.db.arn])[1]`, false, expansionUnknown},
		{`({a = "ready", b = aws_db_instance.db.arn})[*].a`, false, expansionPlan},
		{`length(aws_db_instance.by_count[*].arn)`, false, expansionApply},
		{`length(aws_db_instance.db[*].arn)`, false, expansionPlan},
		{`core::values({a = aws_db_instance.db.arn})[0]`, false, expansionApply},
		{`aws_db_instance.db.arn != "" || true`, false, expansionPlan},
		{`false && aws_db_instance.db.arn != ""`, false, expansionPlan},
		{`local.off ? aws_db_instance.db.arn : "ok"`, false, expansionPlan},
		{`local.invalid ? aws_db_instance.db.arn : "ok"`, false, expansionUnknown},
		{`var.enabled ? aws_db_instance.db.arn : "ok"`, false, expansionApply},
	} {
		w := expansionWalkBudget
		if got := w.expr(m, valuesExpr(t, tc.src), nil, tc.keys, nil); got != tc.want {
			t.Errorf("%s (keys %t): dependency %v, want %v", tc.src, tc.keys, got, tc.want)
		}
		if w.data != 0 {
			t.Fatalf("%s left subsequent expressions in a data source", tc.src)
		}
	}
}

func TestEval2ModuleInstanceDependencies(t *testing.T) {
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared()}, items: map[string]*decl{}}
	block := func(src string) *hcl.Block {
		t.Helper()
		f, ds := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		b := f.Body.(*hclsyntax.Body).Blocks[0]
		return &hcl.Block{Type: b.Type, Labels: b.Labels, Body: b.Body}
	}
	child := func(value string, valid bool) *module {
		return &module{session: m.session, items: map[string]*decl{"output.key": {done: true, invalid: !valid, block: block(`output "key" { value = ` + value + ` }`)}}}
	}
	m.items["module.c"] = &decl{done: true, block: block("module \"c\" {\n source = \"./child\"\n for_each = { west = 1, east = 2 }\n}")}
	m.items["var.region"] = &decl{done: true}
	m.calls = map[string]*moduleCall{"c": {
		shape:     cty.ObjectVal(bindings{"west": cty.Zero, "east": cty.NumberIntVal(1)}),
		instances: []*module{child(`"static"`, true), child(`"invalid"`, false)},
	}}
	for _, tc := range []struct {
		src  string
		want expansionDependency
	}{
		{`keys(module.c)`, expansionPlan},
		{`module.c["west"].key`, expansionPlan},
		{`module.c["east"].key`, expansionUnknown},
		{`module.c["missing"].key`, expansionUnknown},
		{`module.c[var.region].key`, expansionUnknown},
	} {
		w := expansionWalkBudget
		if got := w.expr(m, valuesExpr(t, tc.src), nil, false, nil); got != tc.want {
			t.Errorf("%s: dependency %v, want %v", tc.src, got, tc.want)
		}
	}
}

func TestEval2NonNullKeyProjection(t *testing.T) {
	list := cty.List(cty.String)
	m := &module{items: map[string]*decl{
		"var.list":    {done: true, val: cty.UnknownVal(list)},
		"var.set":     {done: true, val: cty.UnknownVal(cty.Set(cty.String))},
		"local.keys":  {done: true, expr: valuesExpr(t, `keys(var.map)`)},
		"local.draft": {expr: valuesExpr(t, `keys(var.map)`)},
	}}
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`local.keys`, true}, {`local.draft`, false}, {`var.list`, false},
		{`core::tolist(toset(keys(var.map)))`, true}, {`keys(var.map...)`, false}, {`keys(var.map, var.set)`, false},
		{`[for k, v in var.list : (k)]`, true}, {`[for k, v in var.list : v]`, false},
		{`[for k, k in var.list : k]`, false}, {`[for k, v in var.set : k]`, false},
		{`{for k, v in var.list : tostring(k) => k}`, false},
	} {
		if got := expansionNonNullElements(m, valuesExpr(t, tc.src), 0); got != tc.want {
			t.Errorf("%s: non-null elements proof %t, want %t", tc.src, got, tc.want)
		}
	}
}

func TestEval2CountProof(t *testing.T) {
	m := &module{items: map[string]*decl{"var.zero": {done: true, val: cty.Zero}, "var.notReady": {val: cty.Zero}}}
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`var.zero`, true}, {`var.notReady`, false}, {`0`, true}, {`0.5`, false}, {`-1`, false}, {`null`, false},
		{`2 + length(var.list)`, true}, {`var.any + 2`, false}, {`2 * var.any`, false},
		{`max()`, false}, {`max(length(var.list), 2)`, true}, {`min(var.any, 2)`, false},
		{`length([var.list]...)`, false}, {`var.on ? 1 : 2`, true}, {`var.on ? -1 : 2`, false},
	} {
		w := expansionWalkBudget
		if got := w.integer(m, valuesExpr(t, tc.src)); got != tc.want {
			t.Errorf("%s: nonnegative integer proof = %t, want %t", tc.src, got, tc.want)
		}
	}
	for _, tc := range []struct {
		lo, hi  int64
		nonNull bool
		want    bool
	}{
		{0, 0, true, true}, {1, 1, true, true}, {-1, -1, true, false}, {0, 1, true, false}, {1, 1, false, false},
	} {
		b := cty.UnknownVal(cty.Number).Refine().NumberRangeLowerBound(cty.NumberIntVal(tc.lo), true).NumberRangeUpperBound(cty.NumberIntVal(tc.hi), true)
		if tc.nonNull {
			b = b.NotNull()
		}
		w := expansionWalkBudget
		if got := w.count(m, valuesExpr(t, `var.unknown`), b.NewValue()); got != tc.want {
			t.Errorf("%+v: count proof = %t", tc, got)
		}
	}
}
