package provider

import (
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/zclconf/go-cty/cty"
)

// TestBlockResultMatchesGeneralSteps compares the single pass with converting,
// completing and normalizing one after the other.
func TestBlockResultMatchesGeneralSteps(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 5))
	passed := 0
	for range 4000 {
		b, err := compile(randomBlock(random, 3))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range slices.Sorted(maps.Keys(b.fields)) {
			f := b.fields[name]
			in := f.withoutWriteOnly(randomInput(random, f))
			fast, ok := f.blockResult(in)
			if !ok {
				continue
			}
			passed++
			general := f.generalResult(in)
			got, want := builtin.NormalizeSetLengths(fast), builtin.NormalizeSetLengths(general)
			if !got.RawEquals(want) {
				t.Fatalf("%s %#v:\n got %#v\nwant %#v", name, in, got, want)
			}
		}
	}
	if passed < 4000 {
		t.Fatal("too few comparisons", passed)
	}
}

func randomBlock(random *rand.Rand, depth int) *tfjson.SchemaBlock {
	out := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{}, NestedBlocks: map[string]*tfjson.SchemaBlockType{}}
	for _, name := range []string{"a", "b", "c"} {
		types := []cty.Type{cty.String, cty.Number, cty.List(cty.String), cty.Set(cty.String), cty.Map(cty.Number)}
		out.Attributes[name] = &tfjson.SchemaAttribute{AttributeType: types[random.IntN(len(types))], Optional: true, Computed: random.IntN(3) == 0}
	}
	if depth > 0 {
		for _, name := range []string{"x", "y"} {
			mode := []tfjson.SchemaNestingMode{"single", "list", "set", "list", "set"}[random.IntN(5)]
			out.NestedBlocks[name] = &tfjson.SchemaBlockType{NestingMode: mode, Block: randomBlock(random, depth-1)}
		}
	}
	return out
}

// randomInput makes what evaluation does: tuples of objects with the arguments
// that are written down.
func randomInput(random *rand.Rand, f field) cty.Value {
	switch random.IntN(12) {
	case 0:
		return cty.DynamicVal
	case 1:
		return cty.UnknownVal(f.ty)
	case 2:
		return cty.NullVal(cty.DynamicPseudoType)
	}
	if f.nested == nil {
		pick := func(vs ...cty.Value) cty.Value { return vs[random.IntN(len(vs))] }
		text := pick(cty.StringVal("1"), cty.StringVal("2"), cty.NumberIntVal(1), cty.UnknownVal(cty.String))
		if f.ty.IsPrimitiveType() {
			return text
		}
		if f.ty.IsMapType() {
			return cty.ObjectVal(map[string]cty.Value{"k": text})
		}
		return cty.TupleVal([]cty.Value{text, pick(cty.StringVal("1"), cty.UnknownVal(cty.String))})
	}
	items := make([]cty.Value, random.IntN(4))
	for i := range items {
		attrs := map[string]cty.Value{}
		for _, name := range slices.Sorted(maps.Keys(f.nested.fields)) {
			if random.IntN(2) == 0 {
				attrs[name] = randomInput(random, f.nested.fields[name])
			}
		}
		items[i] = cty.ObjectVal(attrs)
	}
	return cty.TupleVal(items)
}
