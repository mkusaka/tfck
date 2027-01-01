package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func provider32Registry(t testing.TB, schema *tfjson.SchemaBlock) (*Registry, *block) {
	t.Helper()
	b, err := compile(schema)
	if err != nil {
		t.Fatal(err)
	}
	return &Registry{types: map[string]*block{"sample_item": b}}, b
}

func TestProvider32ResultSetBounds(t *testing.T) {
	leaf := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"n": {AttributeType: cty.Number, Optional: true}}}
	r, b := provider32Registry(t, &tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{"entry": {NestingMode: "set", Block: leaf}}})
	for code := range 81 { // Four slots, each missing, unknown or concrete.
		state := code
		var values []cty.Value
		var known uint8
		unknown := 0
		for i := range 4 {
			var n cty.Value
			switch state % 3 {
			case 0:
			case 1:
				n = cty.UnknownVal(cty.Number)
				unknown++
			case 2:
				n = cty.NumberIntVal(int64(i % 2))
				known |= 1 << (i % 2)
			}
			state /= 3
			if n != cty.NilVal {
				values = append(values, cty.ObjectVal(map[string]cty.Value{"n": n}))
			}
		}
		in := cty.EmptyTupleVal
		if len(values) > 0 {
			in = cty.TupleVal(values)
		}
		got := r.ResultValue("sample_item", "entry", in)
		if !got.Type().Equals(b.fields["entry"].ty) || got.IsNull() {
			t.Fatalf("%d: set result = %#v", code, got)
		}
		unique := int(known&1 + (known>>1)&1)
		if unknown == 0 {
			if !got.IsWhollyKnown() || got.LengthInt() != unique {
				t.Fatalf("%d: concrete duplicate elimination = %#v", code, got)
			}
		} else if got.Range().LengthLowerBound() < 1 || got.Range().LengthLowerBound() > max(unique, 1) || got.Range().LengthUpperBound() != unique+unknown {
			t.Fatalf("%d: set cardinality cannot include every concrete completion: %#v", code, got.Range())
		}
	}
}

func TestProvider32ResultMapAndComputedParent(t *testing.T) {
	child := map[string]*tfjson.SchemaAttribute{
		"visible": {AttributeType: cty.String, Optional: true},
		"secret":  {AttributeType: cty.String, Optional: true, WriteOnly: true},
		"id":      {AttributeType: cty.String, Computed: true},
	}
	r, b := provider32Registry(t, &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{"outer": {Optional: true, AttributeNestedType: &tfjson.SchemaNestedAttributeType{NestingMode: "single", Attributes: map[string]*tfjson.SchemaAttribute{
			"selected": {Optional: true, Computed: true, AttributeNestedType: &tfjson.SchemaNestedAttributeType{NestingMode: "single", Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.String, Optional: true}}}},
		}}}},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"named": {NestingMode: "map", Block: &tfjson.SchemaBlock{Attributes: child}}},
	})
	row := cty.ObjectVal(map[string]cty.Value{"visible": cty.StringVal("x"), "secret": cty.StringVal("hidden").Mark("ephemeral")})
	got := r.ResultValue("sample_item", "named", cty.ObjectVal(map[string]cty.Value{"secret": row, "id": row}))
	if !got.Type().Equals(b.fields["named"].ty) || got.ContainsMarked() {
		t.Fatalf("map result lost its type or retained write-only data: %#v", got)
	}
	for _, name := range []string{"secret", "id"} {
		item := got.Index(cty.StringVal(name))
		if !item.GetAttr("secret").IsNull() || item.GetAttr("id").IsKnown() || item.GetAttr("visible").AsString() != "x" {
			t.Fatalf("map key %q changed the schema path: %#v", name, item)
		}
	}
	inner := b.ty.AttributeType("outer").AttributeType("selected")
	input := cty.ObjectVal(map[string]cty.Value{"selected": cty.NullVal(inner)}).Mark("sensitive")
	out := r.ResultValue("sample_item", "outer", input)
	raw, _ := out.Unmark()
	if !out.HasMark("sensitive") || raw.GetAttr("selected").IsKnown() {
		t.Fatalf("computed parent should be unknown even if it has no computed child: %#v", out)
	}
}

func TestProvider32ProtectedNestedPaths(t *testing.T) {
	leaf := map[string]*tfjson.SchemaAttribute{"plain": {AttributeType: cty.String, Optional: true}, "token": {AttributeType: cty.String, Optional: true, Sensitive: true}}
	r, b := provider32Registry(t, &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"written": {Optional: true, WriteOnly: true, AttributeNestedType: &tfjson.SchemaNestedAttributeType{NestingMode: "single", Attributes: leaf}},
			"entry": {Optional: true, AttributeNestedType: &tfjson.SchemaNestedAttributeType{NestingMode: "single", Attributes: map[string]*tfjson.SchemaAttribute{
				"written": {Optional: true, WriteOnly: true, AttributeNestedType: &tfjson.SchemaNestedAttributeType{NestingMode: "single", Attributes: leaf}},
			}}},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"named": {NestingMode: "map", Block: &tfjson.SchemaBlock{Attributes: leaf}}},
	})
	row := cty.ObjectVal(map[string]cty.Value{"plain": cty.UnknownVal(cty.String), "token": cty.StringVal("token")})
	v := cty.ObjectVal(map[string]cty.Value{"token": row})
	out := r.MarkSensitive("sample_item", "named", v)
	if item := out.GetAttr("token"); item.IsMarked() || item.GetAttr("plain").IsMarked() || !item.GetAttr("token").HasMark("sensitive") {
		t.Fatalf("marks on the wrong path: %#v", out)
	}
	if got := r.MarkSensitive("missing", "token", v); !got.RawEquals(v) {
		t.Fatal("unregistered schema marked a value")
	}
	if got := (&Registry{types: map[string]*block{"sample_item": {}}}).MarkSensitive("sample_item", "plain", v); !got.RawEquals(v) {
		t.Fatal("unmarked schema added a mark")
	}
	// A map-shaped singleton can also arrive as a tuple before normalization.
	input := cty.TupleVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{"written": row})})
	if got := r.MarkSensitive("sample_item", "entry", input); !got.Index(cty.Zero).GetAttr("written").HasMark("sensitive") {
		t.Fatalf("tuple wrapper hid a write-only child: %#v", got)
	}
	secret := cty.ObjectVal(map[string]cty.Value{"plain": cty.StringVal("ephemeral").Mark("ephemeral")})
	for _, tc := range []struct {
		attrs  map[string]cty.Value
		blocks NestedBlocks
		want   string
	}{
		{map[string]cty.Value{"entry": cty.ObjectVal(map[string]cty.Value{"written": secret})}, nil, ""},
		{map[string]cty.Value{"named": marks.Maybe(v, "sensitive")}, nil, ""},
		{map[string]cty.Value{"named": cty.ObjectVal(map[string]cty.Value{"item": secret})}, nil, "error"},
		{map[string]cty.Value{"named": marks.Maybe(cty.ObjectVal(map[string]cty.Value{"item": row}), "ephemeral")}, nil, "deferred"},
		{nil, NestedBlocks{"written": {Instances: []BlockInstance{{Value: secret}}}}, ""},
	} {
		ds := r.EphemeralDiagnostics("sample_item", tc.attrs, tc.blocks)
		if tc.want == "" && len(ds) != 0 || tc.want != "" && (len(ds) != 1 || ds[0].Attribute != "named" || ds[0].Severity != tc.want) {
			t.Fatalf("lifetime of %#v: got %v, want %s", tc.attrs, ds, tc.want)
		}
	}
	var ds diagnostics
	unknown := b.fields["named"].validate("named", cty.UnknownVal(b.fields["named"].ty), &ds)
	if !unknown.HasMark("sensitive") || len(ds) != 0 {
		t.Fatalf("an unknown object with sensitive children must hide its details: %#v %v", unknown, ds)
	}
}

func TestProvider32NormalizeDetailsAndLegacyBlocks(t *testing.T) {
	obj := cty.Object(map[string]cty.Type{"n": cty.Number})
	leaf := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.String, Optional: true}}}
	_, b := provider32Registry(t, &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"legacy": {AttributeType: cty.List(obj), Optional: true}, "scalars": {AttributeType: cty.List(cty.String), Optional: true},
			"name": {AttributeType: cty.String, Optional: true},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"entry": {NestingMode: "map", Block: leaf}, "limited": {NestingMode: "list", MaxItems: 1, Block: leaf}},
	})
	name := cty.StringVal("sample")
	row := cty.ObjectVal(map[string]cty.Value{"name": name})
	for _, tc := range []struct {
		prefix string
		input  cty.Value
		want   string
	}{
		{"", name.Mark("sensitive"), "name"}, {"outer.", name, "name"}, {"outer.", name.Mark("sensitive"), ""},
	} {
		var ds diagnostics
		b.normalize(tc.prefix, map[string]cty.Value{"nam": tc.input}, &ds, false)
		if len(ds) != 1 || ds[0].Code != "TFCK-V001" || ds[0].Suggestion != tc.want || tc.input.IsMarked() && ds[0].Actual != "" {
			t.Fatalf("typo with prefix %q and marks=%t: %v", tc.prefix, tc.input.IsMarked(), ds)
		}
	}
	var ds diagnostics
	attrs := map[string]cty.Value{"legacy": cty.DynamicVal.Mark("sensitive"), "entry": cty.DynamicVal}
	blocks := NestedBlocks{
		"legacy": {Instances: []BlockInstance{{Value: cty.ObjectVal(map[string]cty.Value{"n": cty.StringVal("2")})}}},
		"entry":  {Instances: []BlockInstance{{Value: row, Label: cty.StringVal("first")}, {Value: row, Label: cty.StringVal("first")}, {Value: row, Label: cty.UnknownVal(cty.String)}, {Value: row, Label: cty.StringVal("2")}}},
	}
	out := b.normalizeBlocks("", attrs, blocks, &ds, true, nil)
	if len(ds) != 0 || !out.GetAttr("legacy").HasMark("sensitive") {
		t.Fatalf("normalizing legacy list: %#v, %v", out, ds)
	}
	clean, _ := out.UnmarkDeep()
	if legacy, named := clean.GetAttr("legacy"), clean.GetAttr("entry"); !legacy.Type().Equals(cty.List(obj)) || !legacy.Index(cty.Zero).GetAttr("n").Equals(cty.NumberIntVal(2)).True() || named.LengthInt() != 4 {
		t.Fatalf("legacy block type or representative label collision: %#v", clean)
	}
	if f := b.fields["scalars"].blockForm(); f.nested != nil {
		t.Fatal("list of strings acquired a block schema")
	}
	for _, marked := range []bool{false, true} {
		var ds diagnostics
		v := cty.DynamicVal
		if marked {
			v = v.Mark("sensitive")
		}
		b.normalizeBlocks("", map[string]cty.Value{"limited": v}, NestedBlocks{"limited": {Instances: []BlockInstance{{Value: row}, {Value: row}}}}, &ds, false, nil)
		if len(ds) != 1 || ds[0].Code != "TFCK-V005" || ds[0].Possible || (ds[0].Actual == "") != marked {
			t.Fatalf("too many list blocks (marked=%t): %v", marked, ds)
		}
	}
}

func TestProvider32LiveFindingsPreserveEvidence(t *testing.T) {
	r, b := provider32Registry(t, &tfjson.SchemaBlock{
		Deprecated: true,
		Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.String, Optional: true, Deprecated: true, Description: "Valid values: ALPHA, BETA."}},
	})
	path := tftypes.NewAttributePath().WithAttributeName("name")
	b.rpc = func(_ context.Context, _ string, _ cty.Value, _ cty.Type, _ bool) []Diagnostic {
		return []Diagnostic{rpcDiagnostic(false, path.WithElementKeyInt(0), "", "", cty.NilVal), rpcDiagnostic(false, path, "", "", cty.NilVal)}
	}
	attrs := map[string]cty.Value{"name": cty.StringVal("other")}
	for range 2 {
		ds := r.Validate(t.Context(), "sample_item", attrs)
		if len(ds) != 2 || ds[0].Code != "TFCK-V004" || ds[1].Code != "TFCK-V010" || !ds[1].topLevel {
			t.Fatalf("live rejection should replace prose only, and preserve exact-path evidence: %+v", ds)
		}
		old := b.rpc
		b.rpc = func(ctx context.Context, name string, v cty.Value, ty cty.Type, show bool) []Diagnostic {
			ds := old(ctx, name, v, ty, show)
			slices.Reverse(ds)
			return ds
		}
	}
}

func FuzzProvider32Documented(f *testing.F) {
	f.Add(int16(-9), uint8(30), int16(20), "ONE", "TWO")
	f.Add(int16(3), uint8(2), int16(2), "alpha", "beta")
	f.Fuzz(func(t *testing.T, start int16, width uint8, query int16, a, b string) {
		lo, hi := int64(start), int64(start)+int64(width)+1
		text := fmt.Sprintf("The value must be between `%d` and `%d` inclusive.", lo, hi)
		c := documentedConstraint(cty.Number, text)
		if c == nil || c.Min != lo || c.Max != hi || c.Permits(cty.NumberIntVal(int64(query))) != (int64(query) >= lo && int64(query) <= hi) {
			t.Fatalf("range parsed incorrectly: %q -> %+v", text, c)
		}
		if documentedConstraint(cty.Number, text+" except on weekends") != nil {
			t.Fatal("accepted a range with an exception")
		}
		if len(a)+len(b) < 128 && a != "" && b != "" && !strings.ContainsAny(a+b, "`\r\n") {
			c := documentedConstraint(cty.String, "Allowed values are `"+a+"` and `"+b+"`.")
			want := []string{a, b}
			if c == nil || !slices.Equal(c.Values, want) {
				t.Fatalf("quoted alternatives: got %+v, want %q", c, want)
			}
		}
	})
}

func FuzzProvider32ValueConversion(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, uint8(0))
	f.Add([]byte{1}, uint8(3))
	f.Add([]byte{2}, uint8(2))
	f.Add([]byte{}, uint8(4))
	f.Fuzz(func(t *testing.T, data []byte, mode uint8) {
		if len(data) > 32 {
			return
		}
		items := make([]cty.Value, len(data))
		for i, b := range data {
			var item cty.Value
			switch b % 7 {
			case 0:
				item = cty.NumberIntVal(int64(b))
			case 1:
				item = cty.StringVal(strconv.Itoa(int(b)))
			case 2:
				item = cty.StringVal("bad")
			case 3:
				item = cty.NullVal(cty.Number)
			case 4:
				item = cty.DynamicVal
			case 5:
				item = cty.UnknownVal(cty.Number)
			case 6:
				item = cty.NumberIntVal(int64(b)).Mark("sensitive")
			}
			items[i] = cty.ObjectVal(map[string]cty.Value{"value": item})
		}
		types := map[string]cty.Type{"value": cty.Number}
		ty := cty.Object(types)
		if mode%4 >= 2 {
			ty = cty.ObjectWithOptionalAttrs(types, []string{"value"})
		}
		if mode%2 == 0 {
			ty = cty.List(ty)
		} else {
			ty = cty.Set(ty)
		}
		input := cty.EmptyTupleVal
		if len(items) != 0 {
			input = cty.TupleVal(items)
		}
		got, err := convertValue(input, ty)
		want, wantErr := convert.Convert(input, ty)
		if (err != nil) != (wantErr != nil) || err == nil && !got.RawEquals(want) {
			t.Fatalf("%#v to %#v: got %#v, %v; want %#v, %v", input, ty, got, err, want, wantErr)
		}
	})
}

func TestProvider32DocumentedAndCatalogUnknowns(t *testing.T) {
	limit := Constraint{Kind: "regex", Pattern: "^a$", pattern: regexp.MustCompile("^a$")}
	for _, val := range []cty.Value{cty.NullVal(cty.String), cty.UnknownVal(cty.String), cty.StringVal("b")} {
		var ds diagnostics
		field{ty: cty.String, sensitive: true, documented: &limit, limits: []Constraint{limit}}.checkDocumented("name", val, &ds)
		if val.IsKnown() && !val.IsNull() {
			if len(ds) != 1 || ds[0].Code != "TFCK-V007" || ds[0].Actual != "" {
				t.Fatalf("sensitive source limit: %v", ds)
			}
		} else if len(ds) != 0 {
			t.Fatalf("unknown or omitted value should not trigger source/prose checking: %v", ds)
		}
	}
	if (Constraint{Kind: "length_range", Min: 1, Max: 2, pattern: regexp.MustCompile("^never$")}).Permits(cty.StringVal("a")) != true {
		t.Fatal("non-regex constraint used an unrelated pattern")
	}
	for _, tc := range []struct {
		input cty.Value
		want  string
	}{
		{cty.NilVal, ""}, {cty.NullVal(cty.String), ""}, {cty.UnknownVal(cty.String), "TFCK-V008"},
	} {
		var ds diagnostics
		limit.check("name", map[string]cty.Value{"name": tc.input}, &ds)
		if tc.want == "" && len(ds) != 0 || tc.want != "" && (len(ds) != 1 || ds[0].Code != tc.want) {
			t.Fatalf("catalog regex on %#v: %v", tc.input, ds)
		}
	}
}
