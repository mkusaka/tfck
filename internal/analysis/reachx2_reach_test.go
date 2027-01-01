package analysis

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func reachx2Input(t *testing.T, m *module, name, body string) *decl {
	t.Helper()
	b := reachx2Block(t, "variable \""+name+"\" {\n"+body+"\n}")
	typ, defaults, ds := typeexpr.TypeConstraintWithDefaults(attributes(b.Body)["type"].Expr)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	exact := typ.WithoutOptionalAttributesDeep()
	d := &decl{block: b, done: true, origin: "symbolic_input", val: cty.UnknownVal(exact), exact: exact, optional: typ, defaults: defaults}
	m.items["var."+name] = d
	return d
}

func TestReachX2WitnessesMatchEvaluation(t *testing.T) {
	m := reachx2Module(t)
	m.base = &hcl.EvalContext{}
	for _, root := range []string{"outer", "left", "right"} {
		reachx2Input(t, m, root, "type = bool")
	}
	for _, leaf := range []struct{ a, b string }{{`"a"`, `"b"`}, {`null`, `"b"`}, {`"a"`, `null`}, {`null`, `null`}} {
		for _, selector := range []string{`.key`, `["key"]`} {
			src := fmt.Sprintf(`(var.outer ? (var.left ? { key = %s } : { key = "excluded", key = %s }) : (var.right ? { key = "c" } : { key = "d" }))%s`, leaf.a, leaf.b, selector)
			e := valuesExpr(t, src)
			want := map[string]bool{}
			for mask := range 8 {
				ctx := &hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(bindings{
					"outer": cty.BoolVal(mask&1 != 0), "left": cty.BoolVal(mask&2 != 0), "right": cty.BoolVal(mask&4 != 0),
				})}}
				v, ds := e.Value(ctx)
				if ds.HasErrors() {
					t.Fatal(ds)
				}
				want[provider.Display(v)] = true
			}
			r := reach{steps: 100}
			r.walk(m, e, nil, nil)
			got := map[string]bool{}
			for _, w := range r.literals {
				got[provider.Display(w.value)] = true
				if text := string(w.at.SliceBytes([]byte(src))); text != provider.Display(w.value) {
					t.Errorf("witness range points to %q instead of %#v", text, w.value)
				}
			}
			if len(r.nulls) > 0 {
				got[provider.Display(cty.NullVal(cty.String))] = true
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s: symbolic witnesses %v, concrete results %v", src, got, want)
			}
		}
	}
}

func TestReachX2WitnessGates(t *testing.T) {
	m := reachx2Module(t)
	m.base = &hcl.EvalContext{Functions: builtin.Scope(t.TempDir()), Variables: bindings{
		"path": cty.ObjectVal(bindings{"module": cty.StringVal("child")}), "terraform": cty.ObjectVal(bindings{"workspace": cty.StringVal("sandbox")}),
	}}
	reachx2Input(t, m, "flag", "type = bool")
	reachx2Input(t, m, "other", "type = bool")
	reachx2Input(t, m, "mode", "type = string\n default = \"test\"")
	reachx2Input(t, m, "obj", "type = object({name = optional(string), values = list(string)})\n default = { name = null, values = [] }")
	m.items["local.nullable"] = &decl{done: true, val: cty.DynamicVal, expr: valuesExpr(t, `var.flag ? null : "set"`)}
	for _, tc := range []struct {
		src, gate, literals, inputs string
		nulls                       int
	}{
		{`var.mode`, "var.mode", "", "var.mode", 0},
		{`var.obj["name"]`, "", "", "var.obj.name", 1},
		{`var.obj.values[0]`, "", "", "", 0},
		{`(null != var.mode) ? var.mode : "fallback"`, "", `"fallback","test"`, "var.mode", 0},
		{`var.mode == "test" ? var.obj.name : var.obj.name`, "", "", "var.obj.name,var.obj.name", 2},
		{`var.other ? local.nullable : "fallback"`, "local.nullable", `"fallback"`, "", 0},
		{`lookup({ child = "yes" }, path.module, "no")`, "", `"yes"`, "", 0},
		{`lookup({ sandbox = "yes" }, terraform.workspace, "no")`, "", `"yes"`, "", 0},
	} {
		r := reach{steps: 100, gates: map[string]bool{tc.gate: true}}
		r.walk(m, valuesExpr(t, tc.src), nil, nil)
		var vals, ins []string
		for _, w := range r.literals {
			vals = append(vals, provider.Display(w.value))
		}
		for _, in := range r.inputs {
			ins = append(ins, in.path)
		}
		slices.Sort(vals)
		slices.Sort(ins)
		if strings.Join(vals, ",") != tc.literals || strings.Join(ins, ",") != tc.inputs || len(r.nulls) != tc.nulls {
			t.Errorf("%s gated by %q: got %q, %q, %d; want %q, %q, %d", tc.src, tc.gate, vals, ins, len(r.nulls), tc.literals, tc.inputs, tc.nulls)
		}
	}

	// The key is known, but it cannot be read as a usable, public string.
	for _, v := range []cty.Value{cty.StringVal("hidden").Mark("sensitive"), cty.NullVal(cty.String), cty.Zero} {
		m.items["var.key"] = &decl{val: v, done: true}
		r := reach{gates: map[string]bool{"var.key": true}}
		if key, ok := r.key(m, valuesExpr(t, `var.key`)); ok {
			t.Errorf("derived concrete key %q from %#v", key, v)
		}
	}
}

func TestReachX2ReachAcrossModules(t *testing.T) {
	root := reachx2Module(t)
	root.base = &hcl.EvalContext{}
	reachx2Input(t, root, "outer", `type = object({ amount = optional(number), missing = optional(string) })
validation {
  condition = var.outer.amount >= 1 && var.outer.amount <= 20
  error_message = "Choose an amount between 1 and 20."
}
validation {
  condition = var.outer.missing != "not allowed"
  error_message = "Choose a different string."
}`)
	child := reachx2Module(t)
	child.prefix, child.parent, child.base = "module.child.", root, root.base
	child.caller = &decl{block: reachx2Block(t, `module "child" {
  source = "./child"
  count = var.outer.amount == 0 ? 0 : 1
  inner = var.outer
}`)}
	child.current = &decl{block: reachx2Block(t, `resource "fixture" "thing" {
  count = var.inner.amount == 0 ? 0 : 1
}`)}
	reachx2Input(t, child, "inner", `type = object({ amount = optional(number), missing = optional(string) })
validation {
  condition = var.inner.amount >= 10 && var.inner.amount <= 40
  error_message = "Choose an amount between 10 and 40."
}`)
	child.inputs = map[string]input{"inner": {expr: valuesExpr(t, `var.outer`)}}
	r := reach{steps: 100}
	r.walk(child, valuesExpr(t, `var.inner.amount`), nil, nil)
	if len(r.inputs) != 1 {
		t.Fatalf("forwarded input paths: %+v", r.inputs)
	}
	domain := r.inputs[0].domain(cty.Number)
	if domain.path != "var.outer.amount" || domain.lower != 10 || domain.upper != 20 {
		t.Errorf("forwarded domain = %+v; want root path with intersection [10, 20]", domain)
	}
	if got := r.inputs[0].domain(cty.String); got.path != "" {
		t.Errorf("claimed numeric input had string domain: %+v", got)
	}
	if got := child.inputsOf(valuesExpr(t, `var.inner.amount`)); !maps.Equal(got, map[string]bool{"module.child.var.inner": true, "var.outer": true}) {
		t.Errorf("forwarded dependencies = %v", got)
	}
	if got := child.expansionInputs(nil); !maps.Equal(got, map[string]bool{"module.child.var.inner": true, "var.outer": true}) {
		t.Errorf("expansion dependencies = %v", got)
	}
	child.expanding = true
	if got := child.expansionInputs(nil); !maps.Equal(got, map[string]bool{"var.outer": true}) {
		t.Errorf("expanding one resource must still account for the caller's gate, got %v", got)
	}
	root.items["local.a"] = &decl{expr: valuesExpr(t, `local.b`)}
	root.items["local.b"] = &decl{expr: valuesExpr(t, `[local.a, var.outer]`)}
	if got := root.inputsOf(valuesExpr(t, `local.a`)); !maps.Equal(got, map[string]bool{"local.a": true, "local.b": true, "var.outer": true}) {
		t.Errorf("recursive aliases: got %v", got)
	}
	m := reachx2Module(t)
	m.base = root.base
	m.parent, m.caller = root, child.caller
	d := reachx2Input(t, m, "arg", `type = string
nullable = false
default = "fallback"`)
	d.nonNull = true
	m.inputs = map[string]input{"arg": {expr: valuesExpr(t, `null`)}}
	r = reach{steps: 100}
	r.walk(m, valuesExpr(t, `var.arg`), nil, nil)
	if len(r.nulls) != 0 {
		t.Error("a null caller argument is replaced by the non-nullable input's default")
	}
}

func TestReachX2OptionalDefaults(t *testing.T) {
	m := reachx2Module(t)
	for _, collection := range []string{"list", "map", "set"} {
		d := reachx2Input(t, m, "input", `type = `+collection+`(object({
  required = string
  omitted = optional(string)
  explicit_null = optional(string, null)
  defaulted = optional(string, "ready")
  child = optional(object({ leaf = optional(string, "ready"), none = optional(string) }), {})
}))`)
		for _, tc := range []struct {
			field string
			want  bool
		}{
			{"required", false}, {"omitted", true}, {"explicit_null", true}, {"defaulted", false}, {"child.leaf", false}, {"child.none", true}, {"missing", false},
		} {
			steps := append([]string{anyElement}, strings.Split(tc.field, ".")...)
			if got := omittable(d, steps); got != tc.want {
				t.Errorf("%s.%s omittable = %t, want %t", collection, tc.field, got, tc.want)
			}
			if collection == "map" {
				steps[0] = "one"
				if got := omittable(d, steps); got != tc.want {
					t.Errorf("map one.%s omittable = %t, want %t", tc.field, got, tc.want)
				}
			}
		}
	}
	if got := fieldType(cty.Map(cty.EmptyObject), []string{"key", "missing"}); got != cty.NilType {
		t.Errorf("missing map entry field has type %#v", got)
	}
	if !readsValue(valuesExpr(t, `var.nested.obj.leaf`), "var.nested.obj") || readsValue(valuesExpr(t, `var.other[0]`), "var.nested.obj") || readsValue(valuesExpr(t, `local.nested.obj`), "var.nested.obj") {
		t.Error("validation overlap must require the same root and shared attribute path")
	}
}

func TestReachX2ReachOnlyInSymbolicMode(t *testing.T) {
	m := reachx2Module(t)
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	m.Provider = reg
	m.base = &hcl.EvalContext{}
	d := reachx2Input(t, m, "flag", "type = bool")
	b := reachx2Block(t, `resource "aws_sqs_queue" "test" { delay_seconds = var.flag ? 9999 : 1 }`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, mode := range []string{"symbolic", "concrete", "assumption", "validation", "canceled", "marked", "known"} {
		m.Concrete, m.validating, m.ctx, m.assume = mode == "concrete", mode == "validation", t.Context(), nil
		d.val = cty.UnknownVal(cty.Bool)
		switch mode {
		case "assumption":
			m.assume = &assumption{}
		case "canceled":
			m.ctx = ctx
		case "marked":
			d.val = d.val.Mark("sensitive")
		case "known":
			d.val = cty.True
		}
		m.report.Diagnostics = nil
		clear(m.seen)
		clear(m.probed)
		m.checkReachable("aws_sqs_queue", "", attributes(b.Body), nil, nil, nil, nil, nil)
		got := m.report.Diagnostics
		if mode == "symbolic" && (len(got) != 1 || got[0].Code != "TFCK_VALUE" || got[0].Actual != "9999" || got[0].Certainty != "possible") || mode != "symbolic" && len(got) != 0 {
			t.Errorf("%s: unexpected reachability diagnostics %+v", mode, got)
		}
	}
}

func TestReachX2ReachLimitsAndTypes(t *testing.T) {
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ validation, arg, code, actual string }{
		{`var.delay >= 9999 && var.delay <= 9999`, `delay_seconds = local.delay`, "TFCK_RANGE", ""},
		{`var.delay >= 9999 && var.delay <= 1`, `delay_seconds = local.delay`, "", ""},
		{`var.delay >= 1 && var.delay <= 1`, `delay_seconds = local.delay`, "", ""},
		{`var.delay > 0`, `tags = try(var.tags["key"], 17)`, "TFCK_VALUE", "17"},
	} {
		m := reachx2Module(t)
		m.Provider = reg
		m.base = &hcl.EvalContext{Functions: builtin.Scope(".")}
		d := reachx2Input(t, m, "delay", `type = number
  validation {
    condition = `+tc.validation+`
    error_message = "Choose a permitted delay."
  }`)
		reachx2Input(t, m, "tags", `type = map(map(string))`)
		m.items["local.delay"] = &decl{expr: valuesExpr(t, `var.delay`), val: d.val, done: true}
		m.current = &decl{block: reachx2Block(t, `resource "aws_sqs_queue" "test" { `+tc.arg+` }`)}
		m.checkReachable("aws_sqs_queue", "", attributes(m.current.block.Body), nil, nil, nil, nil, nil)
		got := m.report.Diagnostics
		if tc.code == "" && len(got) != 0 || tc.code != "" && (len(got) != 1 || got[0].Code != tc.code || tc.actual != "" && got[0].Actual != tc.actual || got[0].Certainty != "possible") {
			t.Errorf("%s, %s: got %+v, want %s with value %q", tc.validation, tc.arg, got, tc.code, tc.actual)
		}
	}
}

func TestReachX2UnavailableInputs(t *testing.T) {
	m := reachx2Module(t)
	m.base = &hcl.EvalContext{}
	d := reachx2Input(t, m, "n", `type = number
  default = 70000`)
	e := valuesExpr(t, `var.n`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, mode := range []string{"symbolic", "unready", "blockless", "invalid", "private", "assignment", "child default", "canceled", "budget"} {
		co := *d
		m.items["var.n"], m.ctx, m.parent, m.inputs = &co, t.Context(), nil, nil
		r := reach{steps: 2}
		switch mode {
		case "unready":
			co.done = false
		case "blockless":
			co.block = nil
		case "invalid":
			co.invalid = true
		case "private":
			co.val = cty.NumberIntVal(70000).Mark("sensitive")
		case "assignment":
			co.val = cty.NumberIntVal(1)
			m.inputs = map[string]input{"n": {v: co.val, expr: valuesExpr(t, `1`)}}
		case "child default":
			co.val = cty.NumberIntVal(70000)
			m.parent = reachx2Module(t)
		case "canceled":
			m.ctx = ctx
		case "budget":
			r.steps = 0
		}
		r.walk(m, e, nil, nil)
		if mode == "symbolic" && (len(r.literals) != 1 || !r.literals[0].value.RawEquals(cty.NumberIntVal(70000)) || len(r.inputs) != 1) || mode != "symbolic" && (len(r.literals) != 0 || len(r.inputs) != 0 || len(r.nulls) != 0) {
			t.Errorf("%s: unexpected reachability literals %v, inputs %v, nulls %v", mode, r.literals, r.inputs, r.nulls)
		}
	}
	if got := m.inputsOf(valuesExpr(t, `path.module`)); len(got) != 0 {
		t.Errorf("path.module is not a caller input: %v", got)
	}
}

func TestReachX2EachNullWitness(t *testing.T) {
	m := reachx2Module(t)
	m.base = &hcl.EvalContext{}
	d := reachx2Input(t, m, "records", `type = map(object({ missing = optional(string) }))`)
	m.items["local.source"] = &decl{expr: valuesExpr(t, `var.records`)}
	owner := &decl{block: reachx2Block(t, `resource "fixture" "test" { for_each = local.source }`)}
	m.current = owner
	for _, tc := range []struct {
		src, absent string
		nulls       int
	}{
		{`each.value.missing`, "", 1}, {`each.value["missing"]`, "", 1}, {`each.value[0]`, "", 0},
		{`each.key`, "", 0}, {`each.key.missing`, "", 0}, {`each.value`, "", 0},
		{`each.value.missing`, "owner", 0}, {`each.value.missing`, "input", 0},
		{`each.value.missing`, "block", 0}, {`each.value.missing`, "iteration", 0},
	} {
		m.items["var.records"] = d
		r := reach{steps: 100, owners: map[*module]*decl{m: owner}}
		switch tc.absent {
		case "owner":
			r.owners = nil
		case "input":
			delete(m.items, "var.records")
		case "block":
			r.owners[m] = &decl{}
		case "iteration":
			r.owners[m] = &decl{block: reachx2Block(t, `resource "fixture" "test" {}`)}
		}
		r.walk(m, valuesExpr(t, tc.src), nil, nil)
		if len(r.nulls) != tc.nulls {
			t.Errorf("%s without %s: got %v, want %d null origins", tc.src, tc.absent, r.nulls, tc.nulls)
		}
	}
	m.items["var.records"] = d
	e := valuesExpr(t, `each.value.missing`)
	for range 2 {
		m.checkReachingNull(e)
	}
	if ds := m.report.Diagnostics; len(ds) != 1 || ds[0].Code != "TFCK_NULL_USE" || ds[0].Certainty != "possible" || m.possible != 0 || len(m.probed) != 1 {
		t.Errorf("want one deduplicated null witness, got %+v; possible = %d", ds, m.possible)
	}
	m.report.Diagnostics = nil
	clear(m.seen)
	clear(m.probed)
	m.blockGates = []hcl.Expression{valuesExpr(t, `each.value.missing != null ? [1] : []`)}
	m.checkReachingNull(e)
	if len(m.report.Diagnostics) != 0 {
		t.Errorf("a dynamic block can prevent null from reaching this use: %+v", m.report.Diagnostics)
	}
	for _, mode := range []string{"assumption", "validation"} {
		m.blockGates, m.assume, m.validating = nil, nil, mode == "validation"
		if mode == "assumption" {
			m.assume = &assumption{}
		}
		m.checkReachingNull(e)
		if len(m.report.Diagnostics) != 0 {
			t.Errorf("%s evaluation must not publish speculative nulls: %+v", mode, m.report.Diagnostics)
		}
	}
}

func FuzzReachX2TraversalSteps(f *testing.F) {
	for _, s := range []string{"a", "with.dot", "quotes\"", "", "${literal}", "ñ", "\n"} {
		f.Add(s, int64(0))
	}
	f.Fuzz(func(t *testing.T, key string, index int64) {
		if len(key) > 256 {
			t.Skip()
		}
		key = cty.NormalizeString(key)
		tr := hcl.Traversal{hcl.TraverseAttr{Name: "outer"}, hcl.TraverseIndex{Key: cty.StringVal(key)}, hcl.TraverseAttr{Name: "leaf"}}
		if got, ok := traversalSteps(tr); !ok || !slices.Equal(got, []string{"outer", key, "leaf"}) {
			t.Fatalf("traversal steps for %q: %q, %t", key, got, ok)
		}
		tr[1] = hcl.TraverseIndex{Key: cty.NumberIntVal(index)}
		if got, ok := traversalSteps(tr); ok || len(got) != 0 {
			t.Fatalf("numeric index %d is not a string path: %q, %t", index, got, ok)
		}
	})
}
