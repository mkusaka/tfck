package analysis

import (
	"context"
	"math"
	"strconv"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func TestValueX2CollectionSamples(t *testing.T) {
	list, mapping := cty.List(cty.String), cty.Map(cty.String)
	funcs := builtin.Scope(t.TempDir())
	ctx := &hcl.EvalContext{Functions: funcs, Variables: bindings{
		"xs": cty.UnknownVal(list), "b": cty.UnknownVal(cty.Bool), "any": cty.DynamicVal,
		"nested": cty.UnknownVal(cty.List(list)), "k": cty.UnknownVal(cty.String),
		"plain":    cty.TupleVal([]cty.Value{cty.StringVal("x"), cty.StringVal("y")}),
		"numbers":  cty.UnknownVal(cty.List(cty.Number)),
		"tuple":    cty.UnknownVal(cty.Tuple([]cty.Type{cty.DynamicPseudoType})),
		"nullable": marks.WithElement(cty.UnknownVal(cty.List(cty.EmptyObject)), cty.NullVal(cty.EmptyObject).Mark("sensitive")),
	}}
	m := &module{session: &session{ctx: t.Context(), Options: (Options{}).withShared()}}
	for _, tc := range []struct {
		src string
		typ cty.Type
	}{
		{`[for x in xs : "value" if x == ""]`, list},
		{`[for x in plain : x if b]`, list},
		{`{for x in xs : x => x if x == ""}`, mapping},
		{`flatten(toset([for x in xs : x]))`, list},
		{`flatten([for x in xs : [x]])`, list},
		{`flatten([[for x in xs : [x]]])`, list},
		{`flatten([for x in nested : x])`, cty.DynamicPseudoType},
		{`flatten([for x in xs : []])`, cty.DynamicPseudoType},
		{`flatten([for x in xs : any])`, cty.DynamicPseudoType},
		{`concat([[for x in xs : x], ["end"]]...)`, cty.DynamicPseudoType},
		{`merge({}, {for x in xs : x => x})`, mapping},
		{`[for x in [any] : x]`, cty.Tuple([]cty.Type{cty.DynamicPseudoType})},
		{`tuple[*]`, cty.Tuple([]cty.Type{cty.DynamicPseudoType})},
		{`b ? tolist(null) : [for x in xs : x]`, list},
		{`b ? [for x in xs : x if false] : null`, cty.EmptyTuple},
		{`b ? null : {for x in xs : x => x if false}`, cty.EmptyObject},
	} {
		t.Run(tc.src, func(t *testing.T) {
			e := valuesExpr(t, tc.src)
			v, ds := e.Value(ctx)
			got := m.collectionValue(e, ctx, v, nil, 0, false)
			if ds.HasErrors() || !got.Type().Equals(tc.typ) || (v.IsKnown() && !got.RawEquals(v)) {
				t.Fatalf("inferred %#v from %#v (%s); want %s", got, v, ds, tc.typ.FriendlyName())
			}
			for _, concrete := range [][]string{nil, {""}, {"x", "", "x"}} {
				xs := cty.ListValEmpty(cty.String)
				if len(concrete) > 0 {
					vals := make([]cty.Value, len(concrete))
					for i, s := range concrete {
						vals[i] = cty.StringVal(s)
					}
					xs = cty.ListVal(vals)
				}
				child := ctx.NewChild()
				child.Variables = bindings{"xs": xs, "b": cty.True}
				actual, ad := e.Value(child)
				if !ad.HasErrors() && !actual.IsNull() && !got.Type().HasDynamicTypes() {
					if _, err := convert.Convert(actual, got.Type()); err != nil {
						t.Fatalf("inferred %s excludes %#v with xs=%#v: %s", got.Type().FriendlyName(), actual, xs, err)
					}
				}
			}
		})
	}
	for _, src := range []string{`[for x in numbers : x if x]`, `[for x in nullable : x if x == null ? null : false]`} {
		e := valuesExpr(t, src)
		v, ds := m.value(e, ctx, nil, 0, false)
		if ds.HasErrors() {
			t.Fatalf("%s: unexpected eager filter error: %s", src, ds)
		}
		if got := m.collectionValue(e, ctx, v, nil, 0, false); got.IsKnown() {
			t.Errorf("%s: an invalid representative filter does not prove an empty result: %#v", src, got)
		}
	}
	for _, depth := range []int{16, 17} {
		e := valuesExpr(t, `[for x in xs : x]`)
		got := m.collectionValue(e, ctx, cty.DynamicVal, nil, depth, false)
		if (depth == 16 && !got.Type().Equals(list)) || (depth == 17 && !got.RawEquals(cty.DynamicVal)) {
			t.Errorf("collection at depth %d: %#v", depth, got)
		}
	}
}

func TestValueX2FlattenLeaf(t *testing.T) {
	str := cty.String
	list, set := cty.List(str), cty.Set(str)
	tuple := cty.Tuple([]cty.Type{list, str})
	for _, tc := range []struct {
		src       string
		typ, leaf cty.Type
	}{
		{`items`, set, str},
		{`items`, tuple, cty.DynamicPseudoType},
		{`[possibly_null, "end"]`, tuple, cty.DynamicPseudoType},
		{`[["first"], "end"]`, cty.Tuple([]cty.Type{cty.Tuple([]cty.Type{str}), str}), str},
		{`[for x in items : [x]]`, cty.List(cty.Tuple([]cty.Type{str})), str},
		{`[for x in items : x]`, cty.List(list), cty.DynamicPseudoType},
	} {
		if got := flattenedType(tc.typ, valuesExpr(t, tc.src)); !got.Equals(tc.leaf) {
			t.Errorf("%s of type %s: leaf %s, want %s", tc.src, tc.typ.FriendlyName(), got.FriendlyName(), tc.leaf.FriendlyName())
		}
	}
}

func TestValueX2LengthOfLocal(t *testing.T) {
	funcs := builtin.Scope(t.TempDir())
	list := cty.List(cty.Number)
	fixed := cty.UnknownVal(list).Refine().CollectionLength(2).NewValue()
	ctx := &hcl.EvalContext{Functions: funcs, Variables: bindings{
		"var":    cty.ObjectVal(bindings{"x": cty.DynamicVal}),
		"local":  cty.ObjectVal(bindings{"x": cty.DynamicVal}),
		"source": fixed,
	}}
	opt := (Options{}).withShared()
	original := decl{done: true, val: cty.DynamicVal, expr: valuesExpr(t, `concat(source, [9])`)}
	unknown := collectionBounds{0, math.MaxInt}
	for _, tc := range []struct {
		name, src string
		d         *decl
		scope     bindings
		steps     int
		cancelled bool
		value     cty.Value
		want      collectionBounds
	}{
		{"resolved", "local.x", &original, nil, 10, false, cty.DynamicVal, collectionBounds{3, 3}},
		{"shadowed", "local.x", &original, bindings{"local": ctx.Variables["local"]}, 10, false, cty.DynamicVal, unknown},
		{"variable", "var.x", &original, nil, 10, false, cty.DynamicVal, unknown},
		{"missing", "local.x", nil, nil, 10, false, cty.DynamicVal, unknown},
		{"pending", "local.x", &decl{expr: original.expr, val: cty.DynamicVal}, nil, 10, false, cty.DynamicVal, unknown},
		{"invalid", "local.x", &decl{expr: original.expr, val: cty.DynamicVal, done: true, invalid: true}, nil, 10, false, cty.DynamicVal, unknown},
		{"synthetic", "local.x", &decl{val: cty.DynamicVal, done: true}, nil, 10, false, cty.DynamicVal, unknown},
		{"budget", "local.x", &original, nil, 0, false, cty.DynamicVal, unknown},
		{"cancelled", "local.x", &original, nil, 10, true, cty.DynamicVal, unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callCtx := t.Context()
			if tc.cancelled {
				cancelled, cancel := context.WithCancel(callCtx)
				cancel()
				callCtx = cancelled
			}
			m := &module{session: &session{ctx: callCtx, Options: opt}, base: ctx, items: map[string]*decl{tc.src: tc.d}}
			w := expansionWalk{steps: tc.steps}
			got := w.length(m, valuesExpr(t, tc.src), ctx, tc.value, tc.scope)
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestValueX2BoundsContainConcreteLengths(t *testing.T) {
	funcs := builtin.Scope(t.TempDir())
	list := cty.List(cty.Number)
	m := &module{session: &session{ctx: t.Context()}}
	for _, tc := range []struct {
		src  string
		want collectionBounds
	}{
		{`concat(xs, [1, 2])`, collectionBounds{4, 6}},
		{`coalesce(xs, [1])`, collectionBounds{2, 4}},
		{`coalesce((b ? xs : null), [1])`, collectionBounds{1, 4}},
		{`coalesce((b ? xs : null), tolist(["1"]))`, collectionBounds{1, 4}},
		{`coalesce((b ? mapnum : null), tomap({fallback = "1"}))`, collectionBounds{1, 4}},
		{`coalesce(null, xs)`, collectionBounds{2, 4}},
		{`toset(xs)`, collectionBounds{1, 4}},
		{`b ? toset(xs) : [1, 1]`, collectionBounds{1, 4}},
		{`b ? [1, 2] : xs`, collectionBounds{2, 4}},
		{`null ? [1, 2] : xs`, collectionBounds{2, 4}},
		{`lookup({a = [for x in xs : x]}, "a", [])`, collectionBounds{2, 4}},
		{`lookup({a = [for x in xs : x]}, "a")`, collectionBounds{2, 4}},
		{`lookup({a = [for x in xs : x], (null) = []}, "a", [])`, collectionBounds{0, math.MaxInt}},
		{`lookup({a = [for x in xs : x]}, null, [])`, collectionBounds{0, math.MaxInt}},
		{`lookup({a = [for x in xs : x]}, [], [])`, collectionBounds{0, math.MaxInt}},
		{`lookup(null_object, "a", [])`, collectionBounds{0, math.MaxInt}},
		{`lookup({a = [for x in xs : x]})`, collectionBounds{0, math.MaxInt}},
		{`lookup({a = [for x in xs : x]}, "a", [], [])`, collectionBounds{0, math.MaxInt}},
		{`coalesce(xs, toset([1, 1]))`, collectionBounds{2, 4}},
		{`[for x in xs : x if b]`, collectionBounds{0, 4}},
		{`(b ? [for x in xs : x] : [1])`, collectionBounds{1, 4}},
		{`try([for x in xs : x], [])`, collectionBounds{0, 4}},
	} {
		t.Run(tc.src, func(t *testing.T) {
			e := valuesExpr(t, tc.src)
			base := &hcl.EvalContext{Functions: funcs, Variables: bindings{
				"xs":     cty.UnknownVal(list).RefineNotNull().Refine().CollectionLengthLowerBound(2).CollectionLengthUpperBound(4).NewValue(),
				"mapnum": cty.UnknownVal(cty.Map(cty.Number)).RefineNotNull().Refine().CollectionLengthLowerBound(2).CollectionLengthUpperBound(4).NewValue(),
				"b":      cty.UnknownVal(cty.Bool), "null_object": cty.NullVal(cty.Object(map[string]cty.Type{"a": list})),
			}}
			v, _ := e.Value(base)
			w := expansionWalkBudget
			got := w.length(m, e, base, v, nil)
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
			for n := 2; n <= 4; n++ {
				for pattern := 0; pattern < 1<<n; pattern++ {
					vals, byKey := make([]cty.Value, n), make(map[string]cty.Value, n)
					for i := range vals {
						vals[i] = cty.NumberIntVal(int64((pattern >> i) & 1))
						byKey[strconv.Itoa(i)] = vals[i]
					}
					for _, b := range []cty.Value{cty.True, cty.False} {
						ctx := &hcl.EvalContext{Functions: funcs, Variables: bindings{"xs": cty.ListVal(vals), "mapnum": cty.MapVal(byKey), "b": b}}
						actual, ds := e.Value(ctx)
						if !ds.HasErrors() && !actual.IsNull() && actual.CanIterateElements() {
							if length := actual.LengthInt(); length < got.lower || length > got.upper {
								t.Fatalf("n=%d pattern=%b b=%#v: length %d is outside %+v", n, pattern, b, length, got)
							}
						}
					}
				}
			}
		})
	}
}
