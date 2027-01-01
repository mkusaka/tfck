package analysis

import (
	"testing"

	"github.com/hashicorp/hcl/v2"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

func TestEval2MarkLocations(t *testing.T) {
	str := cty.String
	item := cty.ObjectVal(bindings{"public": cty.StringVal("plain"), "private": cty.StringVal("hidden").Mark("sensitive")})
	list := marks.WithElement(cty.UnknownVal(cty.List(item.Type())), item)
	mapping := marks.WithElement(cty.UnknownVal(cty.Map(item.Type())), item)
	plain := cty.ObjectVal(bindings{"public": cty.StringVal("one"), "private": cty.StringVal("two")})
	ctx := &hcl.EvalContext{Functions: builtin.Scope(t.TempDir()), Variables: bindings{
		"l": list, "m": mapping, "other": cty.MapVal(bindings{"k": plain}),
		"empty": cty.MapValEmpty(item.Type()), "nilmap": cty.NullVal(mapping.Type()),
		"k": cty.StringVal("k"), "secretKey": cty.StringVal("k").Mark("sensitive"),
		"unknownKey": cty.UnknownVal(str), "flag": cty.UnknownVal(cty.Bool),
		"mixed":      cty.MapVal(bindings{"k": item, "p": plain}),
		"secretText": cty.StringVal("hidden").Mark("sensitive"),
		"markedMap":  mapping.Mark("sensitive"),
		"privateSet": marks.WithElement(cty.UnknownVal(cty.Set(item.Type())), item),
		"secrets":    marks.WithElement(cty.UnknownVal(cty.Map(str)), cty.UnknownVal(str).Mark("sensitive")),
	}}
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared()}}
	for _, tc := range []struct {
		src, sensitivity string
		value            cty.Value
	}{
		{`(m).k.private`, "error", cty.NilVal},
		{`l[0].private`, "error", cty.NilVal},
		{`(l[*].private)[0]`, "error", cty.NilVal},
		{`(l[*].public)[0]`, "", cty.NilVal},
		{`(privateSet[*].private)[0]`, "error", cty.NilVal},
		{`[m[k].private][0]`, "error", cty.NilVal},
		{`[for x in [m[k]] : x.private]`, "error", cty.NilVal},
		{`[for x in l : x.private]`, "error", cty.NilVal},
		{`[for x in l : x.public]`, "", cty.NilVal},
		{`{key = m[k].public}.key`, "", cty.NilVal},
		{`{(merge(m, {k = {public = "key", private = "not-a-key"}}).k.public) = 1}.key`, "", cty.NumberIntVal(1)},
		{`m[k].public`, "", cty.NilVal},
		{`m[k].private`, "error", cty.NilVal},
		{`other[secretKey].public`, "error", cty.StringVal("one")},
		{`mixed[unknownKey].private`, "deferred", cty.NilVal},
		{`core::keys(m)`, "", cty.NilVal},
		{`core::length(m)`, "", cty.NilVal},
		{`values(m)[0].private`, "error", cty.NilVal},
		{`values(m)[0].public`, "", cty.NilVal},
		{`merge(m, empty, nilmap)[k].private`, "error", cty.NilVal},
		{`merge(m, other, nilmap)[k].private`, "", cty.StringVal("two")},
		{`merge(other, m)[k].private`, "deferred", cty.NilVal},
		{`merge(m, { k = { public = "x", private = "y" } }, other).k.public`, "", cty.StringVal("one")},
		{`keys(merge(m, other))`, "", cty.NilVal},
		{`merge(markedMap, other)[k].private`, "error", cty.StringVal("two")},
		{`merge(m, {"1" = mixed.p})[1].private`, "deferred", cty.NilVal},
		{`merge(m, other)[unknownKey].private`, "deferred", cty.NilVal},
		{`merge(m, secrets)[k]`, "deferred", cty.NilVal},
		{`merge({k = mixed.k}, m)[k].private`, "deferred", cty.NilVal},
		{`merge([m, other]...)[k].private`, "deferred", cty.NilVal},
		{`try(m[k].public, [][0], secretText)`, "deferred", cty.NilVal},
		{`try(m[k].public, "short circuit", secretText)`, "", cty.NilVal},
		{`try("first", secretText)`, "", cty.StringVal("first")},
		{`can(m[k].private)`, "", cty.NilVal},
		{`(true ? m : empty)[k].private`, "error", cty.NilVal},
		{`(false ? empty : m)[k].private`, "error", cty.NilVal},
		{`(true ? other : m)[k].private`, "", cty.StringVal("two")},
		{`(flag ? m : other)[k].private`, "deferred", cty.NilVal},
		{`"${m[k].private}"`, "error", cty.NilVal},
		{`"%{ for obj in [mixed.k] }${obj.private}%{ endfor }"`, "error", cty.NilVal},
		{`!(secretText == "")`, "error", cty.NilVal},
		{`{(secretKey) = m[k].public}`, "error", cty.NilVal},
	} {
		e := valuesExpr(t, tc.src)
		got, ds := m.value(e, ctx, nil, 0, false)
		if ds.HasErrors() {
			t.Errorf("%s: %s", tc.src, ds)
			continue
		}
		if status := marks.Status(got, "sensitive"); status != tc.sensitivity {
			t.Errorf("%s: sensitivity %q, want %q", tc.src, status, tc.sensitivity)
		}
		if raw, _ := got.UnmarkDeep(); tc.value != cty.NilVal && !raw.RawEquals(tc.value) {
			t.Errorf("%s = %#v, want %#v", tc.src, raw, tc.value)
		}
	}
	for _, src := range []string{`"${m}"`, `"${l[0].private}"`} {
		e, ds := hcljson.ParseExpression([]byte(src), "value.tf.json")
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		got, ds := m.value(e, ctx, nil, 0, false)
		if ds.HasErrors() || marks.Status(got, "sensitive") == "" {
			t.Errorf("JSON %s lost the sensitivity of a projected value: %s", src, ds)
		}
	}
	for _, src := range []string{`(abs("z")).x`, `l[null]`, `m[missing]`, `("s").x`, `(abs("z"))[*]`, `{m.k = 1}`, `core::try()`, `merge(m, other)[null]`, `(null ? m : other)`, `({} ? m : other)`, `missing ? m : other`, `privateSet[*].missing`} {
		e := valuesExpr(t, src)
		_, want := e.Value(ctx)
		_, got := m.value(e, ctx, nil, 0, false)
		if !want.HasErrors() || !got.HasErrors() || want[0].Summary != got[0].Summary {
			t.Errorf("%s: got %s, want HCL error %s", src, got, want)
		}
	}
}
