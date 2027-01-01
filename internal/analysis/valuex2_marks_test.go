package analysis

import (
	"fmt"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

func TestValueX2ProjectedMarks(t *testing.T) {
	item := cty.ObjectVal(bindings{"public": cty.True, "private": cty.False.Mark("sensitive")})
	mp := cty.Map(item.Type())
	list := cty.List(item.Type())
	virtual := marks.WithElement(cty.UnknownVal(mp), item)
	ctx := &hcl.EvalContext{Functions: builtin.Scope(t.TempDir()), Variables: bindings{
		"m": virtual, "l": marks.WithElement(cty.UnknownVal(list), item),
		"k": cty.UnknownVal(cty.String), "secret": cty.StringVal("key").Mark("sensitive"),
		"known": cty.MapVal(map[string]cty.Value{"key": item}), "plain": cty.UnknownVal(list),
		"clear": cty.MapVal(map[string]cty.Value{"key": cty.ObjectVal(bindings{"public": cty.True, "private": cty.False})}),
		"other": cty.UnknownVal(mp), "any": cty.DynamicVal,
		"nullable": marks.WithElement(cty.UnknownVal(list), cty.NullVal(item.Type()).Mark("sensitive")),
	}}
	m := &module{}
	for _, tc := range []struct {
		src, sensitivity string
		want             cty.Type
	}{
		{`"value=${m.key.public}"`, "", cty.String},
		{`"value=${m.key.private}"`, "error", cty.String},
		{`"%{for x in [m.key.public]}${x}%{endfor}"`, "", cty.String},
		{`"%{for x in [merge(m, known).key.private]}${x}%{endfor}"`, "error", cty.String},
		{`m.key.private == false`, "error", cty.Bool},
		{`m.key.public == false`, "", cty.Bool},
		{`!merge(m, known).key.private`, "error", cty.Bool},
		{`!m.key.public`, "", cty.Bool},
		{`{(m.key.public) = 1}`, "", cty.DynamicPseudoType},
		{`{(merge(m, known).key.private) = 1}`, "error", cty.Object(map[string]cty.Type{"false": cty.Number})},
		{`(l[*].public)`, "", cty.List(cty.Bool)},
		{`(l[*].private)`, "error", cty.List(cty.Bool)},
		{`(nullable[*].private)`, "deferred", cty.List(cty.Bool)},
		{`plain[*].public`, "", cty.List(cty.Bool)},
		{`m[any]`, "deferred", cty.DynamicPseudoType},
		{`values(m)[0].private`, "error", cty.Bool},
		{`keys([m]...)`, "deferred", cty.List(cty.String)},
		{`merge(m, other)["key"].private`, "deferred", cty.Bool},
		{`merge(m, known)[k].private`, "deferred", cty.Bool},
		{`merge(m, {key = {public = true, private = false}})[k]`, "deferred", cty.DynamicPseudoType},
		{`values(merge(m, known))`, "deferred", list},
		{`keys(merge(m, known))`, "", cty.List(cty.String)},
		{`keys(merge(m, {other="plain"}))`, "", cty.List(cty.String)},
		{`keys(merge(known, known))`, "", cty.List(cty.String)},
		{`merge(any, {key="plain"})`, "", cty.DynamicPseudoType},
		{`keys(coalesce(m, clear))`, "deferred", cty.List(cty.String)},
		{`coalesce(m, clear)["key"].private`, "deferred", cty.Bool},
		{`known[k]`, "deferred", item.Type()},
		{`({key = true})[secret]`, "deferred", cty.Bool},
		{`known[secret].public`, "error", cty.Bool},
		{`try({}.missing, m.key.public, sensitive("last"))`, "deferred", cty.DynamicPseudoType},
		{`can(m.key.private)`, "", cty.Bool},
	} {
		t.Run(tc.src, func(t *testing.T) {
			got, ds := m.value(valuesExpr(t, tc.src), ctx, nil, 0, false)
			if ds.HasErrors() || !got.Type().Equals(tc.want) || marks.Status(got, "sensitive") != tc.sensitivity {
				t.Fatalf("type %s, sensitivity %q, diagnostics %s; want %s, %q", got.Type().FriendlyName(), marks.Status(got, "sensitive"), ds, tc.want.FriendlyName(), tc.sensitivity)
			}
		})
	}

	ctx.Variables["short"] = cty.MapVal(map[string]cty.Value{"key": item.Mark("ephemeral")})
	for _, src := range []string{`merge(short, m)["key"]`, `merge(short, m).key`} {
		got, ds := m.value(valuesExpr(t, src), ctx, nil, 0, false)
		if ds.HasErrors() || marks.Status(got, "ephemeral") != "deferred" || marks.Status(got, "sensitive") != "deferred" {
			t.Errorf("%s: either map may supply the marked value; got %#v (%s)", src, got, ds)
		}
	}

	for _, src := range []string{`{}["missing"].a.b`, `(missing).a.b`, `merge(m, known)[null]`, `merge(m, {key = "plain"})[tostring(null)]`, `l[null]`, `l[*].missing`, `can()`, `null ? m : m`, `m ? m : m`, `{(missing) = 1}`, `{m.key = 1}`, `known.absent`, `length(m, l)`, `values(m, l)`} {
		e := valuesExpr(t, src)
		_, want := e.Value(ctx)
		_, got := m.value(e, ctx, nil, 0, false)
		if len(got) != len(want) || got.HasErrors() != want.HasErrors() {
			t.Errorf("%s: diagnostics %s, want %s", src, got, want)
		} else if src == `known.absent` && (len(got) == 0 || got[0].Summary != want[0].Summary) {
			t.Errorf("%s: diagnostics %s, want %s", src, got, want)
		}
	}
}

func TestValueX2MergeOverride(t *testing.T) {
	m := &module{}
	shape := cty.ObjectVal(bindings{"public": cty.StringVal("unused"), "private": cty.StringVal("hidden").Mark("sensitive")})
	for i := range 8 {
		key := fmt.Sprintf("key%d", i)
		plain := cty.ObjectVal(bindings{"public": cty.StringVal(key), "private": cty.StringVal("plain")})
		virtual := marks.WithElement(cty.UnknownVal(cty.Map(shape.Type())), shape)
		known := cty.MapVal(map[string]cty.Value{key: plain})
		ctx := &hcl.EvalContext{Functions: builtin.Scope(t.TempDir()), Variables: bindings{
			"virtual": virtual, "known": known, "key": cty.StringVal(key),
			"concrete": cty.MapVal(map[string]cty.Value{key: shape, "other": shape}),
		}}
		for _, pair := range [][2]string{
			{`merge(virtual, known)[key].private`, `merge(concrete, known)[key].private`},
			{fmt.Sprintf(`core::merge(virtual, known).%s.public`, key), fmt.Sprintf(`merge(concrete, known).%s.public`, key)},
		} {
			got, ds := m.value(valuesExpr(t, pair[0]), ctx, nil, 0, false)
			want, wd := valuesExpr(t, pair[1]).Value(ctx)
			if ds.HasErrors() || wd.HasErrors() || !got.RawEquals(want) {
				t.Errorf("%s: got %#v (%s), want %#v (%s)", pair[0], got, ds, want, wd)
			}
		}
	}
}

func TestValueX2OpaqueMarks(t *testing.T) {
	v := marks.WithElement(cty.UnknownVal(cty.Map(cty.String)), cty.StringVal("hidden").Mark("sensitive"))
	ctx := &hcl.EvalContext{Variables: bindings{"m": v}}
	m := &module{}
	e := valuesExpr(t, `m`).(hclsyntax.Expression)
	for _, depth := range []int{24, 25} {
		got, ds := m.markedValue(e, ctx, nil, depth, false)
		want := "error"
		if depth == 25 {
			want = "deferred"
		}
		if ds.HasErrors() || marks.Status(got, "sensitive") != want {
			t.Errorf("depth %d: got %q, want %q (%s)", depth, marks.Status(got, "sensitive"), want, ds)
		}
	}
	ctx.Functions = builtin.Scope(t.TempDir())
	ctx.Variables["ordinary"] = cty.StringVal("hidden").Mark("sensitive")
	for _, tc := range []struct{ src, want string }{{`can(m.bad)`, "deferred"}, {`can(ordinary)`, ""}} {
		probe := valuesExpr(t, tc.src).(hclsyntax.Expression)
		if got, ds := m.markedValue(probe, ctx, nil, 25, false); ds.HasErrors() || marks.Status(got, "sensitive") != tc.want {
			t.Errorf("%s: opaque evaluation returned %#v (%s), want sensitivity %q", tc.src, got, ds, tc.want)
		}
	}
	got, ds := opaqueValue(valuesExpr(t, `m.bad.more`), ctx)
	if !ds.HasErrors() || got.IsMarked() {
		t.Errorf("invalid traversal: got %#v (%s)", got, ds)
	}
}
