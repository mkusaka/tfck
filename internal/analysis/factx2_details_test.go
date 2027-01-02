package analysis

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

func TestLookupProjectionDiagnostic(t *testing.T) {
	const object = `{for k, v in items : k => v}`
	m := &module{items: map[string]*decl{
		"local.projection": {expr: block2Expr(t, object)},
		"other.projection": {expr: block2Expr(t, object)},
		"local.concrete":   {expr: block2Expr(t, `{a=1}`)},
	}}
	scopes := builtin.Scope(t.TempDir())
	ctx := &hcl.EvalContext{Functions: scopes, Variables: bindings{
		"items": cty.UnknownVal(cty.Map(cty.String)),
		"local": cty.ObjectVal(bindings{"projection": cty.UnknownVal(cty.Map(cty.String)), "concrete": cty.MapVal(bindings{"a": cty.StringVal("x")})}),
		"other": cty.ObjectVal(bindings{"projection": cty.UnknownVal(cty.Map(cty.String))}),
	}}
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`lookup(local.projection, "k", [])`, true},
		{`lookup(local.concrete, "k", [])`, false},
		{`lookup(other.projection, "k", [])`, false},
		{`lookup(local.missing, "k", [])`, false},
		{`lookup(local.projection, [])`, false},
		{`lookup(local.projection, "k", [[]]...)`, false},
		{`element(local.projection, 0, [])`, false},
		{`local.projection`, false},
		{`lookup(` + object + `, "k", [])`, false},
	} {
		x := block2Expr(t, tc.src)
		got := m.lookupInProjection(&hcl.Diagnostic{Expression: x, EvalContext: ctx, Summary: "Error in function call"})
		if got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.src, got, tc.want)
		}
	}
	if m.lookupInProjection(&hcl.Diagnostic{Expression: block2Expr(t, `lookup(local.projection, null, [])`), EvalContext: ctx, Summary: "Invalid function argument"}) {
		t.Error("invalid key is not a projection error")
	}
	for _, src := range []string{`true ? ` + object + ` : {}`, `false ? {} : ` + object, `merge({}, ` + object + `)`, `core::try({}, ` + object + `)`} {
		if !m.fromObjectFor(block2Expr(t, src), 0) {
			t.Errorf("lost projection from %s", src)
		}
	}
	for i := 1; i <= 25; i++ {
		m.items[fmt.Sprintf("local.level%d", i)] = &decl{expr: block2Expr(t, fmt.Sprintf("local.level%d", i-1))}
	}
	m.items["local.level0"] = &decl{expr: block2Expr(t, object)}
	for _, n := range []int{24, 25} {
		if got := m.fromObjectFor(block2Expr(t, fmt.Sprintf("local.level%d", n-1)), 0); got != (n == 24) {
			t.Errorf("projection at depth %d: %t", n, got)
		}
	}
}

func TestAttributeRepairPath(t *testing.T) {
	const key = "terraform_data.item"
	object := func(fields bindings) cty.Value { return cty.ObjectVal(fields) }
	record := object(bindings{"holder": object(bindings{"name": cty.StringVal("value")})})
	scope := bindings{"terraform_data": object(bindings{"item": record}), "data": object(bindings{"sample": object(bindings{"item": record})}), "ephemeral": object(bindings{"sample": object(bindings{"item": record})})}
	m := &module{items: map[string]*decl{
		key: {block: &hcl.Block{Type: "resource"}}, "data.sample.item": {block: &hcl.Block{Type: "data"}}, "ephemeral.sample.item": {block: &hcl.Block{Type: "ephemeral"}}, "other.item": {block: &hcl.Block{Type: "module"}},
	}}
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`terraform_data.item.holdr`, true}, {`terraform_data.item.holder.nam`, false},
		{`data.sample.item.holdr`, true}, {`ephemeral.sample.item.holdr`, true},
		{`[{ holder = { name = "value" } }][0].holder.nam`, true},
		{`{ a = { name = "value" } }.aa`, true},
		{`[for x in [{ name = "value" }] : x.nam]`, true},
		{`[for x in [{ name = "value" }] : x.name if "not-bool"]`, false},
		{`[for terraform_data in [terraform_data.item.holdr] : terraform_data]`, true},
		{`[for x in [{ name = "value" }] : x.name] == terraform_data.item.holdr`, true},
	} {
		e := block2Expr(t, tc.src)
		_, ds := e.Value(&hcl.EvalContext{Variables: scope})
		if len(ds) != 1 {
			t.Fatalf("%s: expected one HCL diagnostic, got %s", tc.src, ds)
		}
		if d := ds[0]; d.Summary == "Unsupported attribute" {
			if got := m.fixedAttributeShape(e, d, nil, nil); got != tc.want {
				t.Errorf("%s: safe edit = %t, want %t", tc.src, got, tc.want)
			}
		} else if tc.want {
			t.Errorf("%s was not an unsupported attribute: %s", tc.src, d)
		}
	}
	e := block2Expr(t, `x.nam`)
	iter := block2Expr(t, `[for x in [{ name = "value" }] : x.nam]`).(*hclsyntax.ForExpr)
	vars := bindings{"x": cty.ObjectVal(bindings{"name": cty.StringVal("value")})}
	_, ds := e.Value(&hcl.EvalContext{Variables: vars})
	if len(ds) != 1 || !m.fixedAttributeShape(e, ds[0], vars, iter) || m.fixedAttributeShape(e, ds[0], vars, nil) {
		t.Fatalf("repair needs the representative's declared shape: %s", ds)
	}
}

func TestRelaxedInstanceContext(t *testing.T) {
	for _, root := range []string{"terraform_data", "data", "ephemeral"} {
		prefix := root + ".item"
		if root != "terraform_data" {
			prefix = root + ".example.item"
		}
		m := &module{items: map[string]*decl{prefix: {done: true, virtual: true}}}
		makeVars := func(v cty.Value) bindings {
			obj := cty.ObjectVal(bindings{"item": v})
			if root != "terraform_data" {
				obj = cty.ObjectVal(bindings{"example": obj})
			}
			return bindings{root: obj}
		}
		collType := cty.List(cty.Object(map[string]cty.Type{"value": cty.String}))
		list := cty.UnknownVal(collType).Refine().NotNull().CollectionLengthLowerBound(2).NewValue()
		for _, tc := range []struct {
			suffix string
			value  cty.Value
			want   bool
		}{
			{`[0].value`, list, false}, {`[2].value`, list, true},
			{`[i].value`, list, true}, {`[i].value`, list.Mark("sensitive"), true},
			{`[i].value`, cty.NullVal(cty.List(cty.String)), true},
			{``, list, false}, {`.value`, cty.EmptyObjectVal, false},
		} {
			ctx := (&hcl.EvalContext{Variables: makeVars(tc.value)}).NewChild()
			ctx.Variables = bindings{"i": cty.NumberIntVal(2)}
			walk := expansionWalkBudget
			got := m.withoutOptionalInstances(ctx, &walk, map[*decl]cty.Value{}, block2Expr(t, prefix+tc.suffix))
			if (got != ctx) != tc.want {
				t.Errorf("%s%s: adjusted=%t, want %t", prefix, tc.suffix, got != ctx, tc.want)
			}
			if tc.want && tc.value.IsMarked() {
				v, _ := block2Expr(t, prefix).Value(got)
				if !v.HasMark("sensitive") {
					t.Error("relaxation dropped a sensitive mark")
				}
			}
		}
		e := block2Expr(t, prefix+"[2].value")
		rootType := makeVars(list)[root].Type()
		for _, vars := range []bindings{nil, {root: cty.NullVal(rootType)}, {root: cty.UnknownVal(rootType)}, {root: cty.EmptyObjectVal}, {root: cty.True}} {
			ctx := &hcl.EvalContext{Variables: vars}
			walk := expansionWalkBudget
			if got := m.withoutOptionalInstances(ctx, &walk, map[*decl]cty.Value{}, e); got != ctx {
				t.Errorf("invented instance for %s with %v", e.Range(), vars)
			}
		}
	}
}

type factx2PanicExpr struct{ hcl.Expression }

func (factx2PanicExpr) Value(*hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	panic("evaluation failed")
}

func TestDiagnosticDisplayCannotReplaceError(t *testing.T) {
	// This expression models a failing diagnostic-only reevaluation, not the original evaluation.
	if got := diagnosticValue(factx2PanicExpr{}, nil); got != cty.NilVal {
		t.Errorf("panicking diagnostic probe returned %#v", got)
	}
	if got := diagnosticType(cty.NilVal); got != "" {
		t.Errorf("missing value displayed as %q", got)
	}
	m := &module{session: &session{ctx: t.Context(), seen: map[string]bool{}}}
	e := block2Expr(t, `true`)
	r := e.Range()
	m.evalDiags(e, nil, cty.True, hcl.Diagnostics{{Severity: hcl.DiagWarning, Summary: "Non-error from HCL", Subject: &r}}, nil, nil)
	if len(m.report.Diagnostics) != 0 {
		t.Errorf("warning entered error-only path: %+v", m.report.Diagnostics)
	}
}

func TestMarkedDiagnosticCannotSuggestAnAttribute(t *testing.T) {
	e := block2Expr(t, `object.nam`)
	ctx := &hcl.EvalContext{Variables: bindings{"object": cty.ObjectVal(bindings{"name": cty.True})}}
	_, ds := e.Value(ctx)
	if len(ds) != 1 || ds[0].Summary != "Unsupported attribute" {
		t.Fatal(ds)
	}
	for _, marked := range []bool{false, true} {
		for _, fixes := range []bool{false, true} {
			s := &session{Options: Options{FixSources: fixes}, ctx: t.Context(), seen: map[string]bool{}}
			m := &module{session: s}
			v := cty.DynamicVal
			if marked {
				v = v.Mark("sensitive")
			}
			m.evalDiags(e, ctx, v, ds, nil, nil)
			if len(s.report.Diagnostics) != 1 {
				t.Fatalf("diagnostics: %+v", s.report.Diagnostics)
			}
			d := s.report.Diagnostics[0]
			if (d.Expected == "name" && d.Suggestion == "name") == marked || d.AmbiguousSuggestion != (fixes && !marked) {
				t.Errorf("marked=%t fixes=%t: %+v", marked, fixes, d)
			}
		}
	}
}

func TestDiagnosticComprehensionScope(t *testing.T) {
	record := cty.TupleVal([]cty.Value{cty.EmptyObjectVal})
	for _, src := range []string{`[[for y in hidden : y.wrong], [for y in public : y.wrong]]`, `[for y in [for z in public : z.wrong] : y]`} {
		e := block2Expr(t, src)
		ctx := &hcl.EvalContext{Variables: bindings{"public": record, "hidden": record.Mark("sensitive")}}
		_, ds := e.Value(ctx)
		if len(ds) == 0 {
			t.Fatal("expected at least one failing comprehension")
		}
		for _, d := range ds {
			if d.Summary != "Unsupported attribute" {
				continue
			}
			want := d.Subject.Start.Byte != strings.Index(src, "y.wrong")+1 || !strings.Contains(src, "hidden")
			if got := diagnosticScopeVisible(e, ctx, d); got != want {
				t.Errorf("%s at %s: visible=%t, want %t", src, d.Subject, got, want)
			}
		}
	}
}

func TestFunctionDiagnosticParameters(t *testing.T) {
	fn := function.New(&function.Spec{
		Params:   []function.Parameter{{Name: "flag", Type: cty.Bool}, {Name: "title", Type: cty.String}},
		VarParam: &function.Parameter{Name: "numbers", Type: cty.Number},
		Type:     function.StaticReturnType(cty.String),
		Impl:     func([]cty.Value, cty.Type) (cty.Value, error) { return cty.StringVal("ok"), nil },
	})
	ctx := (&hcl.EvalContext{Functions: map[string]function.Function{"mixed": fn}}).NewChild()
	for _, tc := range []struct{ src, want string }{
		{`mixed([], "ok")`, "bool"}, {`mixed(true, [])`, "string"},
		{`mixed(true, "ok", [])`, "number"}, {`mixed(true, "ok", 1, [])`, "number"},
		{`mixed([true, [], 1]...)`, "string"},
	} {
		e := block2Expr(t, tc.src)
		_, ds := e.Value(ctx)
		if len(ds) != 1 {
			t.Fatalf("%s: got %s", tc.src, ds)
		}
		got := typeDetails(e, ds[0])
		if got.Expected != tc.want || !strings.HasPrefix(got.Actual, "tuple") {
			t.Errorf("%s: got %+v, want %s and tuple", tc.src, got, tc.want)
		}
	}
}

func FuzzFunctionArgumentDetails(f *testing.F) {
	for i := range byte(4) {
		f.Add("arg", i, false)
		f.Add("same parameter", i, true)
	}
	f.Fuzz(func(t *testing.T, name string, position byte, expanded bool) {
		if len(name) > 128 {
			t.Skip()
		}
		index := int(position % 4)
		fn := function.New(&function.Spec{
			Params:   []function.Parameter{{Name: name, Type: cty.Bool}, {Name: name, Type: cty.String}},
			VarParam: &function.Parameter{Name: name, Type: cty.Number},
			Type:     function.StaticReturnType(cty.String),
			Impl: func([]cty.Value, cty.Type) (cty.Value, error) {
				return cty.NilVal, function.NewArgErrorf(index, "outside the allowed domain")
			},
		})
		const args = `true, "title", 2, 3`
		source := "mixed(" + args + ")"
		if expanded {
			source = "mixed([" + args + "]...)"
		}
		e := block2Expr(t, source)
		ctx := &hcl.EvalContext{Functions: map[string]function.Function{"mixed": fn}}
		_, ds := e.Value(ctx)
		if len(ds) != 1 || ds[0].Summary != "Invalid function argument" {
			t.Fatal(ds)
		}
		want := []string{"bool", "string", "number", "number"}[index]
		if got, _ := functionArgumentType(e, ds[0]); got != want {
			t.Fatalf("argument %d of %s: expected type %q, got %q", index, source, want, got)
		}
	})
}

func TestIndexDiagnosticTypes(t *testing.T) {
	ctx := &hcl.EvalContext{Variables: bindings{
		"list": cty.ListVal([]cty.Value{cty.True}), "map": cty.MapVal(bindings{"a": cty.True}),
		"bad": cty.EmptyTupleVal, "absent": cty.StringVal("absent"), "secret": cty.StringVal("secret").Mark("sensitive"),
	}}
	for _, tc := range []struct {
		src  string
		want provider.Details
	}{
		{`list[bad]`, provider.Details{Expected: "number", Actual: "tuple([])"}},
		{`map[bad]`, provider.Details{Expected: "string", Actual: "tuple([])"}},
		{`map[absent]`, provider.Details{Expected: "a", Actual: `"absent"`}}, {`secret[bad]`, provider.Details{}},
	} {
		e := block2Expr(t, tc.src)
		_, ds := e.Value(ctx)
		if len(ds) != 1 {
			t.Fatalf("%s: got %s", tc.src, ds)
		}
		got := typeDetails(e, ds[0])
		if got.Expected != tc.want.Expected || got.Actual != tc.want.Actual {
			t.Errorf("%s: got %+v, want %+v", tc.src, got, tc.want)
		}
	}
}
