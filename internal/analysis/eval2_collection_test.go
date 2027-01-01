package analysis

import (
	"fmt"
	"math"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

func TestEval2CollectionShape(t *testing.T) {
	str := cty.String
	list, set, mapping := cty.List(str), cty.Set(str), cty.Map(str)
	vars := bindings{
		"l": cty.UnknownVal(list), "s": cty.UnknownVal(set), "m": cty.UnknownVal(mapping),
		"b": cty.UnknownVal(cty.Bool), "v": cty.UnknownVal(str), "u": cty.DynamicVal,
		"secret": cty.UnknownVal(list).Mark("sensitive"),
	}
	ctx := &hcl.EvalContext{Functions: builtin.Scope(t.TempDir()), Variables: vars}
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared()}}
	for _, tc := range []struct {
		src  string
		want cty.Type
	}{
		{`([for x, x in l : x])`, list},
		{`[for k, x in l : k if true]`, cty.List(cty.Number)},
		{`[for k, x in m : k if b]`, list},
		{`[for x in l : x if false]`, cty.EmptyTuple},
		{`{for x in l : x => x if false}`, cty.EmptyObject},
		{`{for x in l : x => x...}`, cty.Map(list)},
		{`core::tomap({for x in l : x => x})`, mapping},
		{`toset([for x in l : x])`, set},
		{`tolist([for x in l : x])`, list},
		{`b ? [for x in l : x] : [for x in s : x]`, list},
		{`b ? [for x in l : x] : null`, list},
		{`b ? null : [for x in l : x]`, list},
		{`concat([], [for x in l : x])`, list},
		{`concat([for x in l : x], ["end"])`, list},
		{`merge({}, {for x in l : x => x}, tomap(null))`, mapping},
		{`merge({a = "x"}, {for x in l : x => x})`, mapping},
		{`flatten([for x in l : [x]])`, list},
		{`flatten(s)`, list},
		{`v[*]`, list},
		{`b ? [for x in l : x] : u`, cty.DynamicPseudoType},
		{`b ? u : [for x in l : x]`, cty.DynamicPseudoType},
	} {
		e := valuesExpr(t, tc.src)
		v, ds := m.value(e, ctx, nil, 0, false)
		if ds.HasErrors() {
			t.Errorf("%s: %s", tc.src, ds)
			continue
		}
		got := m.collectionValue(e, ctx, v, nil, 0, false)
		if !got.Type().Equals(tc.want) {
			t.Errorf("%s: got %#v, want %#v", tc.src, got.Type(), tc.want)
		}
		if m.possible != 0 {
			t.Fatalf("%s left subsequent diagnostics in a conditional scope", tc.src)
		}
	}
	for _, src := range []string{`concat([], [for x in secret : x])`, `flatten([[for x in secret : [x]]])`, `{for x in secret : x => x...}`} {
		e := valuesExpr(t, src)
		v, ds := m.value(e, ctx, nil, 0, false)
		if got := m.collectionValue(e, ctx, v, nil, 0, false); ds.HasErrors() || marks.Status(got, "sensitive") == "" {
			t.Errorf("%s lost sensitivity: %#v, %s", src, got, ds)
		}
	}
}

func TestEval2FilteredKnownCollections(t *testing.T) {
	str := cty.String
	private := cty.ObjectVal(bindings{"visible": cty.StringVal("open"), "hidden": cty.StringVal("private").Mark("sensitive")})
	public := cty.ObjectVal(bindings{"visible": cty.StringVal("other"), "hidden": cty.StringVal("open")})
	ctx := &hcl.EvalContext{Functions: builtin.Scope(t.TempDir()), Variables: bindings{
		"single": cty.TupleVal([]cty.Value{private}), "mixed": cty.TupleVal([]cty.Value{private, public}),
		"pick": cty.UnknownVal(cty.Bool), "items": cty.UnknownVal(cty.List(str)),
	}}
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared()}}
	for _, tc := range []struct {
		src, status string
		want        cty.Type
	}{
		{`[for i, x in single : i if pick]`, "", cty.List(cty.Number)},
		{`[for x in single : x.visible if pick]`, "", cty.List(str)},
		{`[for x in single : x.hidden if pick]`, "error", cty.List(str)},
		{`[for x in mixed : x.hidden if pick]`, "deferred", cty.List(str)},
		{`{for x in items : x.missing => x}`, "", cty.DynamicPseudoType},
		{`[for x in items : x.missing]`, "", cty.DynamicPseudoType},
		{`[for x in items : x if x.missing]`, "", cty.DynamicPseudoType},
	} {
		e := valuesExpr(t, tc.src)
		v, ds := m.value(e, ctx, nil, 0, false)
		if ds.HasErrors() {
			t.Fatalf("%s: %s", tc.src, ds)
		}
		got := m.collectionValue(e, ctx, v, nil, 0, false)
		if !got.Type().Equals(tc.want) || marks.Status(got, "sensitive") != tc.status {
			t.Errorf("%s: type %#v, sensitivity %q; want %#v and %q", tc.src, got.Type(), marks.Status(got, "sensitive"), tc.want, tc.status)
		}
	}
}

func TestEval2CollectionLength(t *testing.T) {
	str := cty.String
	list, set, mapping := cty.List(str), cty.Set(str), cty.Map(str)
	funcs := builtin.Scope(t.TempDir())
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared()}, base: &hcl.EvalContext{Functions: funcs}}
	for n := 2; n <= 4; n++ {
		length := func(typ cty.Type, a, b int) cty.Value {
			return cty.UnknownVal(typ).Refine().CollectionLengthLowerBound(a).CollectionLengthUpperBound(b).NewValue()
		}
		l, s, mp := length(list, n, n+1), length(set, n, n+1), length(mapping, n, n+1)
		v := cty.UnknownVal(str)
		ctx := &hcl.EvalContext{Functions: funcs, Variables: bindings{
			"l": l, "s": s, "m": mp, "b": cty.UnknownVal(cty.Bool), "k": v,
			"obj": cty.ObjectVal(bindings{"a": l}), "flag": cty.False,
			"var": cty.ObjectVal(bindings{"l": l.RefineNotNull(), "s": s}),
		}}
		m.items = map[string]*decl{"var.l": {done: true, val: l.RefineNotNull()}, "var.s": {done: true, val: s}}
		for _, tc := range []struct {
			src        string
			lo, hi     int
			resultType cty.Type
		}{
			{`concat(l, [k])`, n + 1, n + 2, list},
			{`false ? [k] : l`, n, n + 1, list},
			{`true ? l : [k]`, n, n + 1, list},
			{`b ? null : l`, n, n + 1, list},
			{`b ? l : null`, n, n + 1, list},
			{`b ? l : [k]`, 1, n + 1, list},
			{`[for x in l : x if b]`, 0, n + 1, cty.DynamicPseudoType},
			{`[for x in l : x]`, n, n + 1, cty.DynamicPseudoType},
			{`{for x in l : x => 1...}`, 0, n + 1, cty.DynamicPseudoType},
			{`[for x in [k, k] : x if b]`, 0, 2, cty.DynamicPseudoType},
			{`(l)[*]`, n, n + 1, list},
			{`(s)[*]`, n, n + 1, list},
			{`([k, k])[*]`, 2, 2, list},
			{`(k)[*]`, 0, 1, list},
			{`("known")[*]`, 1, 1, list},
			{`{(k) = "first", a = "again"}`, 1, 2, cty.DynamicPseudoType},
			{`core::toset(l)`, 1, n + 1, set},
			{`toset(s)`, n, n + 1, set},
			{`keys(m)`, n, n + 1, list},
			{`try(var.l, [k])`, n, n + 1, cty.DynamicPseudoType},
			{`try(var.l, [k])`, n, n + 1, list},
			{`coalesce(var.l, [k])`, n, n + 1, list},
			{`coalesce(l, [k])`, 1, n + 1, list},
			{`coalesce(s, [k, k])`, 1, n + 1, set},
			{`coalesce(l, s)`, n, n + 1, list},
			{`coalesce(m, {a = k})`, 1, n + 1, mapping},
			{`b ? s : s`, n, n + 1, set},
			{`b ? [k, k] : s`, 1, n + 1, set},
			{`lookup(obj, "a", [k])`, n, n + 1, list},
			{`lookup({a = [k], "a" = l}, "a", [])`, n, n + 1, list},
			{`lookup({a = [k]}, "b", l)`, n, n + 1, list},
			{`lookup({a = [k], (k) = []}, "a", l)`, 0, math.MaxInt, list},
			{`concat([l, [k]]...)`, 0, math.MaxInt, list},
		} {
			t.Run(fmt.Sprintf("%d/%s/%s", n, tc.resultType.FriendlyName(), tc.src), func(t *testing.T) {
				w := expansionWalkBudget
				got := w.length(m, valuesExpr(t, tc.src), ctx, cty.UnknownVal(tc.resultType), nil)
				if got != (collectionBounds{tc.lo, tc.hi}) {
					t.Errorf("got %+v, want [%d, %d]", got, tc.lo, tc.hi)
				}
			})
		}
	}
	if got := valueBounds(cty.SetVal([]cty.Value{cty.UnknownVal(str), cty.StringVal("a")})); got != (collectionBounds{1, 2}) {
		t.Errorf("set with an unknown member can have one or two members, got %+v", got)
	}
	for _, v := range []cty.Value{cty.True, cty.StringVal("text"), cty.NullVal(list)} {
		if got := valueBounds(v); got != (collectionBounds{0, math.MaxInt}) {
			t.Errorf("%#v has no collection length, got %+v", v, got)
		}
	}
}
