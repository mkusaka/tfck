package analysis

import (
	"fmt"
	"slices"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func rest2Module(t testing.TB, opt Options) *module {
	t.Helper()
	s := &session{Options: opt.withShared(), rootDir: opt.Root, ctx: t.Context(), sources: map[string][]byte{}, seen: map[string]bool{}, budget: 50000}
	return s.newModule(nil, ".", "", nil)
}

func rest2Body(t testing.TB, filename, src string) hcl.Body {
	t.Helper()
	f, ds := hclsyntax.ParseConfig([]byte(src), filename, hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	return f.Body
}

func rest2Blocks(body hcl.Body, kind string) hcl.Blocks {
	var out hcl.Blocks
	for _, b := range body.(*hclsyntax.Body).Blocks {
		if b.Type == kind {
			out = append(out, b.AsHCLBlock())
		}
	}
	return out
}

func TestRest2ProjectionOrigin(t *testing.T) {
	m := rest2Module(t, Options{})
	top := rest2Module(t, Options{})
	mid := rest2Module(t, Options{})
	mid.parent, m.parent = top, mid
	mid.inputs = map[string]input{"items": {expr: valuesExpr(t, "var.root.nested.k"), r: hcl.Range{Filename: "mid.tf"}}}
	top.inputs = map[string]input{"root": {expr: valuesExpr(t, `{ nested = { k = { key = { actual = "target", n = "wrong" } } } }`)}}
	m.inputs = map[string]input{"m": {expr: valuesExpr(t, "var.items"), r: hcl.Range{Filename: "child.tf"}}}
	m.items = map[string]*decl{"local.a": {expr: valuesExpr(t, "var.m")}, "module.no_projection": {}}
	const field = "each.value.n"
	const filtered = "{for k,v in local.a : k => {other = v.n, n = v.actual} if v.n != null}"
	setEach := func(src string) {
		m.current = &decl{block: &hcl.Block{Body: hcl.EmptyBody()}}
		if src != "" {
			m.current.block.Body = rest2Body(t, "each.tf", "for_each = "+src)
		}
	}
	setEach(filtered)
	at := valuesExpr(t, field)
	for _, filter := range []bool{false, true} {
		name, key, via := m.projection(at, filter)
		if !filter && name != "" || filter && (name != "m" || key != "actual" || !slices.Equal(via, []hcl.Range{m.items["local.a"].expr.Range()})) {
			t.Errorf("allow filter %t: %q %q %v", filter, name, key, via)
		}
	}
	for _, tc := range []struct {
		label string
		key   cty.Value
		want  bool
	}{
		{"known", cty.StringVal("key"), true},
		{"unknown", cty.UnknownVal(cty.String), false},
		{"marked", cty.StringVal("key").Mark("sensitive"), false},
	} {
		r, via, ok := m.origin(at, bindings{"each": cty.ObjectVal(map[string]cty.Value{"key": tc.key})})
		if ok != tc.want {
			t.Errorf("%s origin: %v %v %t", tc.label, r, via, ok)
		} else if ok {
			data := []byte(`{ nested = { k = { key = { actual = "target", n = "wrong" } } } }`)
			if !r.CanSliceBytes(data) || string(r.SliceBytes(data)) != `"target"` || !slices.Equal(via, []hcl.Range{m.items["local.a"].expr.Range(), m.inputs["m"].r, mid.inputs["items"].r}) {
				t.Errorf("incorrect origin or assignment chain: %v %v", r, via)
			}
		}
	}
	delete(mid.inputs, "items")
	if r, via, ok := m.origin(valuesExpr(t, "var.m"), nil); !ok || r != m.inputs["m"].expr.Range() || len(via) != 0 {
		t.Errorf("unresolved parent input should stop tracing: %v %v %t", r, via, ok)
	}
	for _, src := range []string{
		"", "local.missing", "path.module", "module.no_projection", "{a = 1}",
		"[for k, v in var.m : v]", "{for k, v in var.m : k => v...}",
		`{for k, v in var.m : k => {"n${null}" = v.actual}}`,
		`{for v in var.m : "fixed" => v}`,
	} {
		setEach(src)
		if name, field, via := m.projection(at, true); name != "" || field != "" || len(via) != 0 {
			t.Errorf("%q incorrectly traced to %s.%s: %v", src, name, field, via)
		}
	}
	m.current = &decl{}
	if _, _, ok := m.origin(at, nil); ok {
		t.Error("found an origin outside of an instance")
	}
	setEach("var.absent")
	if _, _, ok := m.origin(at, bindings{"each": cty.ObjectVal(map[string]cty.Value{"key": cty.StringVal("key")})}); ok {
		t.Error("found an origin without an input")
	}
}

func TestRest2BoundsEvidence(t *testing.T) {
	for _, typ := range []cty.Type{cty.String, cty.Number} {
		m := rest2Module(t, Options{})
		m.current = &decl{block: &hcl.Block{Body: rest2Body(t, "each.tf", "for_each = var.m")}}
		at := valuesExpr(t, "each.value.n")
		object := cty.Object(map[string]cty.Type{"n": typ})
		typeOfMap := cty.Map(object)
		comparison := "v.n <= 9"
		if typ == cty.String {
			comparison = `v.n == "small"`
		}
		declared := func(condition string) decl {
			return decl{done: true, val: cty.UnknownVal(typeOfMap), block: &hcl.Block{Body: rest2Body(t, "var.tf", "validation { condition = "+condition+" }")}}
		}
		loop := func(src string) string { return fmt.Sprintf("[for v in %s : %s]", src, comparison) }
		valid := declared("alltrue(" + loop("values(var.m)") + ")")
		m.items = map[string]*decl{"var.m": &valid}
		d, _ := m.checkBounds(at)
		if d.path != "v.n" || typ == cty.String && len(d.choices) != 1 || typ == cty.Number && d.upper != 9 {
			t.Errorf("%s constraint: %+v", typ.FriendlyName(), d)
		}
		for label, change := range map[string]func(*decl){
			"known":          func(d *decl) { d.val = cty.MapValEmpty(object) },
			"marked":         func(d *decl) { d.val = d.val.Mark("sensitive") },
			"unfinished":     func(d *decl) { d.done = false },
			"invalid":        func(d *decl) { d.invalid = true },
			"no declaration": func(d *decl) { d.block = nil },
			"not a map":      func(d *decl) { d.val = cty.UnknownVal(cty.List(object)) },
			"no such field":  func(d *decl) { d.val = cty.UnknownVal(cty.Map(cty.EmptyObject)) },
		} {
			copy := valid
			change(&copy)
			m.items["var.m"] = &copy
			if d, _ := m.checkBounds(at); d.path != "" {
				t.Errorf("%s gave a bound: %+v", label, d)
			}
		}
		for _, condition := range []string{
			"alltrue()", "alltrue(var.m)", "alltrue(" + loop("var.m") + "...)",
			"alltrue(" + loop("keys(var.m)") + ")", "alltrue(" + loop("values()") + ")",
			"alltrue(" + loop("values(var.m, var.m)") + ")", "alltrue(" + loop("values(var.m...)") + ")",
		} {
			copy := declared(condition)
			m.items["var.m"] = &copy
			if d, _ := m.checkBounds(at); d.path != "" {
				t.Errorf("%s gave a bound: %+v", condition, d)
			}
		}
	}
}
