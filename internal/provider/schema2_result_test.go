package provider

import (
	"context"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
)

func TestResultCompletesNestedValues(t *testing.T) {
	attrs := map[string]*tfjson.SchemaAttribute{
		"input": {AttributeType: cty.Number, Optional: true},
		"total": {AttributeType: cty.Number, Optional: true, Computed: true},
		"token": {AttributeType: cty.String, Optional: true, WriteOnly: true},
	}
	leaf := &tfjson.SchemaBlock{Attributes: attrs}
	b, err := compile(&tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"computed": {Computed: true, Optional: true, AttributeNestedType: &tfjson.SchemaNestedAttributeType{NestingMode: "single", Attributes: map[string]*tfjson.SchemaAttribute{"child": {AttributeType: cty.String, Optional: true}}}},
	}, NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"group": {NestingMode: "group", Block: leaf}, "list": {NestingMode: "list", Block: leaf}, "set": {NestingMode: "set", Block: leaf}, "map": {NestingMode: "map", Block: leaf},
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := &Registry{types: map[string]*block{"sample_item": b}}
	value := cty.ObjectVal(map[string]cty.Value{"input": cty.StringVal("3"), "token": cty.StringVal("hidden").Mark("ephemeral")})
	want := cty.ObjectVal(map[string]cty.Value{"input": cty.NumberIntVal(3), "total": cty.UnknownVal(cty.Number), "token": cty.NullVal(cty.String)})
	typedNull := cty.NullVal(b.fields["list"].nested.ty)
	for _, tc := range []struct {
		name, field string
		in, want    cty.Value
	}{
		{"group tuple", "group", cty.TupleVal([]cty.Value{value}), want},
		{"list tuple", "list", cty.TupleVal([]cty.Value{value}), cty.ListVal([]cty.Value{want})},
		{"unknown list element", "list", cty.TupleVal([]cty.Value{cty.DynamicVal}), cty.ListVal([]cty.Value{cty.UnknownVal(want.Type())})},
		{"null list element", "list", cty.TupleVal([]cty.Value{typedNull}), cty.ListVal([]cty.Value{typedNull})},
		{"marked list element", "list", cty.TupleVal([]cty.Value{want.Mark("sensitive")}), cty.ListVal([]cty.Value{want}).Mark("sensitive")},
		{"computed object", "computed", cty.NullVal(b.fields["computed"].ty), cty.UnknownVal(b.fields["computed"].ty)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := r.ResultValue("sample_item", tc.field, tc.in)
			gotRaw, _ := got.UnmarkDeep()
			wantRaw, _ := tc.want.UnmarkDeep()
			if !gotRaw.RawEquals(wantRaw) || got.HasMarkDeep("sensitive") != tc.want.HasMarkDeep("sensitive") || got.HasMarkDeep("ephemeral") {
				t.Fatalf("got %#v; want %#v", got, tc.want)
			}
		})
	}
	set := r.ResultValue("sample_item", "set", cty.TupleVal([]cty.Value{value, value, want}))
	lo, hi := set.Range().LengthLowerBound(), set.Range().LengthUpperBound()
	if lo != 1 || hi != 3 {
		t.Fatalf("set with computed properties: got %d..%d, want 1..3", lo, hi)
	}
}

func TestNestedCoercionPreservesMarksAndCounts(t *testing.T) {
	leaf := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.String, Required: true}}}
	b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"named": {NestingMode: "map", Block: leaf},
		"once":  {NestingMode: "single", Block: leaf},
		"many":  {NestingMode: "list", MaxItems: 1, Block: leaf},
	}})
	if err != nil {
		t.Fatal(err)
	}
	name := cty.StringVal("inside")
	row := cty.MapVal(map[string]cty.Value{"name": name})
	for _, tc := range []struct {
		field string
		value cty.Value
		pick  func(cty.Value) cty.Value
	}{
		{"once", row.Mark("sensitive"), func(v cty.Value) cty.Value { return v }},
		{"named", cty.MapVal(map[string]cty.Value{"key": row}).Mark("sensitive"), func(v cty.Value) cty.Value { return v.Index(cty.StringVal("key")) }},
		{"many", cty.TupleVal([]cty.Value{row}).Mark("sensitive"), func(v cty.Value) cty.Value { return v.Index(cty.Zero) }},
	} {
		var ds diagnostics
		got := b.fields[tc.field].coerce(tc.field, tc.value, &ds)
		real, _ := got.UnmarkDeep()
		if len(ds) != 0 || !got.HasMark("sensitive") || !tc.pick(real).GetAttr("name").RawEquals(name) {
			t.Fatalf("%s: marked nested value = %#v, %+v", tc.field, got, ds)
		}
	}
	for _, name := range []string{"once", "many"} {
		var ds diagnostics
		f := b.fields[name]
		f.coerce(name, cty.TupleVal([]cty.Value{row, row}).Mark("sensitive"), &ds)
		if len(ds) != 1 || ds[0].Code != "TFCK-V005" || ds[0].Actual != "" {
			t.Fatalf("%s: marked excessive block count = %+v", name, ds)
		}
	}
	var ds diagnostics
	f := b.fields["once"]
	f.required = true
	f.coerce("once", cty.EmptyTupleVal, &ds)
	if len(ds) != 1 || ds[0].Code != "TFCK-V005" || ds[0].Expected != "one block" {
		t.Fatalf("required singleton cannot be empty: %+v", ds)
	}
}

func TestValidationOfCollectionAttributesAndSampleTypes(t *testing.T) {
	obj := cty.Object(map[string]cty.Type{"name": cty.String})
	raw := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"legacy": {AttributeType: cty.Set(obj), Optional: true},
		"plain":  {AttributeType: cty.List(cty.String), Optional: true},
	}, NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"args": {NestingMode: "list", MinItems: 1, Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.String, Required: true}}}},
	}}
	b, err := compile(raw)
	if err != nil {
		t.Fatal(err)
	}
	r := &Registry{types: map[string]*block{"sample_item": b}}
	if r.PlainAttribute("sample_item", "legacy") || !r.PlainAttribute("sample_item", "plain") || r.PlainAttribute("sample_item", "args") {
		t.Fatal("list/set-of-object compatibility was not confined to attributes that can be blocks")
	}
	value := cty.ObjectVal(map[string]cty.Value{"name": cty.StringVal("ok")})
	b.rpc = func(_ context.Context, _ string, v cty.Value, _ cty.Type, _ bool) []Diagnostic {
		if got := v.GetAttr("legacy"); !got.RawEquals(cty.SetVal([]cty.Value{value})) {
			t.Errorf("legacy set block: %#v", got)
		}
		return nil
	}
	if ds := r.ValidateBlocks(t.Context(), "sample_item", map[string]cty.Value{"legacy": cty.DynamicVal, "args": cty.DynamicVal}, NestedBlocks{"legacy": {Instances: []BlockInstance{{Value: value}}}, "args": {Instances: []BlockInstance{{Value: value}}}}); len(ds) != 0 {
		t.Fatalf("valid legacy blocks: %+v", ds)
	}
	b.rpc = nil
	bad := cty.ObjectVal(map[string]cty.Value{"name": cty.UnknownVal(cty.EmptyObject)})
	if ds := r.ValidateBlocks(t.Context(), "sample_item", map[string]cty.Value{"args": cty.DynamicVal}, NestedBlocks{"args": {UnknownCount: true, AdditionalMin: 1, Instances: []BlockInstance{{Value: bad, Sample: true, Source: 13}}}}); len(ds) != 1 || ds[0].Code != "TFCK-V006" || ds[0].Severity != "warning" || !ds[0].Possible || ds[0].Source != 13 {
		t.Fatalf("an untyped iterator in a representative block is not a definite type error: %+v", ds)
	}
	if ds := r.Validate(t.Context(), "sample_item", map[string]cty.Value{"args": cty.UnknownVal(cty.List(obj))}); len(ds) != 1 || ds[0].Code != "TFCK-V008" {
		t.Fatalf("minimum-only count with unknown collection should defer: %+v", ds)
	}
	unsure := cty.TupleVal([]cty.Value{cty.UnknownVal(obj), cty.UnknownVal(obj)})
	f := b.fields["args"]
	f.ty, f.mode, f.min, f.max = cty.Set(obj), "set", 0, 1
	var ds diagnostics
	f.coerce("args", unsure, &ds)
	if len(ds) != 1 || ds[0].Code != "TFCK-V008" {
		t.Fatalf("uncertain size of set should defer the maximum: %+v", ds)
	}
}
