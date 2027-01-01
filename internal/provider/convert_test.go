package provider

import (
	"testing"

	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func TestConvertValue(t *testing.T) {
	inner := cty.Object(map[string]cty.Type{"n": cty.Number, "l": cty.List(cty.String)})
	outer := cty.Object(map[string]cty.Type{"b": cty.List(inner), "s": cty.Set(inner)})
	block := func(n, l cty.Value) cty.Value { return cty.ObjectVal(map[string]cty.Value{"n": n, "l": l}) }
	one := block(cty.StringVal("1"), cty.TupleVal([]cty.Value{cty.StringVal("a"), cty.NumberIntVal(2)}))
	two := block(cty.NumberIntVal(1), cty.ListVal([]cty.Value{cty.StringVal("a"), cty.StringVal("2")}))
	unknown := block(cty.UnknownVal(cty.Number), cty.NullVal(cty.List(cty.String)))
	marked := block(cty.NumberIntVal(1).Mark("m"), cty.EmptyTupleVal)
	wrong := block(cty.StringVal("x"), cty.EmptyTupleVal)
	tuple := func(items ...cty.Value) cty.Value { return cty.TupleVal(items) }
	for _, items := range []cty.Value{tuple(), tuple(one), tuple(one, two), tuple(two, unknown), tuple(marked, one), tuple(wrong),
		tuple(cty.ObjectVal(map[string]cty.Value{"n": cty.Zero})), cty.DynamicVal, tuple(two).Mark("m"), tuple(cty.DynamicVal, two), cty.StringVal("x")} {
		for _, ty := range []cty.Type{cty.List(inner), cty.Set(inner), cty.List(cty.DynamicPseudoType), inner} {
			same(t, items, ty)
		}
		same(t, tuple(cty.ObjectVal(map[string]cty.Value{"b": items, "s": items})), cty.List(outer))
	}
}

func same(t *testing.T, v cty.Value, ty cty.Type) {
	t.Helper()
	want, wantErr := convert.Convert(v, ty)
	got, err := convertValue(v, ty)
	if (err == nil) != (wantErr == nil) || err == nil && !got.RawEquals(want) {
		t.Errorf("%#v to %#v:\ngot  %#v %v\nwant %#v %v", v, ty, got, err, want, wantErr)
	}
}
