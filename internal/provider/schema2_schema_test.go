package provider

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

const schema2Address = "registry.terraform.io/example/sample"

func TestSnapshotSchemaKinds(t *testing.T) {
	load := func(t *testing.T, providers string) (*Registry, error) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "schema.json")
		if err := os.WriteFile(file, []byte(`{"format_version":"1.0","provider_schemas":{`+providers+`}}`), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(file, "")
	}
	const identity = `"resource_identity_schemas":{"sample_item":{"attributes":{"id":{"type":"string","required_for_import":true},"region":{"type":"string","optional_for_import":true}}}}`
	r, err := load(t, `"`+schema2Address+`":{`+identity+`,
		"resource_schemas":{"sample_item":{"block":{"deprecated":true,"attributes":{"computed":{"type":"string","computed":true}}}}},
		"data_source_schemas":{"sample_item":{"block":{}}},
		"ephemeral_resource_schemas":{"sample_item":{"block":{}}},
		"action_schemas":{"sample_item":{"block":{"attributes":{"name":{"type":"string","required":true}}}}},
		"provider":{"block":{"attributes":{"region":{"type":"string","required":true}}}},
		"functions":{"zero":{"return_type":"number"}}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	key := ResourceKey(schema2Address, "sample_item")
	wantIdentity := cty.ObjectWithOptionalAttrs(map[string]cty.Type{"id": cty.String, "region": cty.String}, []string{"region"})
	if got := r.IdentityType(key); !got.Equals(wantIdentity) {
		t.Fatalf("identity: got %#v, want %#v", got, wantIdentity)
	}
	if !r.Computed(key, "computed") || r.Computed(key, "missing") || r.Computed("sample_missing", "computed") {
		t.Fatal("computed metadata used for the wrong attribute or schema")
	}
	if ds := r.Validate(t.Context(), key, nil); len(ds) != 1 || ds[0].Code != "TFCK-V004" || ds[0].Severity != "warning" {
		t.Fatalf("deprecated type: %+v", ds)
	}
	for _, prefix := range []string{"data.", "ephemeral.", "action."} {
		key := ResourceKey(schema2Address, prefix+"sample_item")
		if !r.Type(key).IsObjectType() || r.IdentityType(key) != cty.NilType {
			t.Fatalf("%s: type %#v, identity %#v", key, r.Type(key), r.IdentityType(key))
		}
	}
	if ds := r.Validate(t.Context(), ResourceKey(schema2Address, "action.sample_item"), nil); len(ds) != 1 || ds[0].Code != "TFCK-V002" || ds[0].Attribute != "name" {
		t.Fatalf("missing action argument: %+v", ds)
	}
	if fn := r.Functions(schema2Address)["zero"]; fn.VarParam() != nil {
		t.Fatal("a fixed-arity function got a variadic parameter")
	}
	if _, ok := r.Type("terraform_data").AttributeTypes()["store"]; ok {
		t.Fatal("an explicit snapshot must not assume the Terraform 1.16 store block")
	}
	native, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	if !native.Type("terraform_data").HasAttribute("store") || !isBlockAt(native, "terraform_data", "store") || !native.IdentityType("terraform_data").Equals(cty.Object(map[string]cty.Type{"id": cty.String})) {
		t.Fatal("the default Terraform schema lost the store block or its import identity")
	}
	for name, providers := range map[string]string{
		"duplicate canonical provider": `"example/sample":{},"` + schema2Address + `":{}`,
		"nil provider":                 `"example/sample":null`,
		"invalid address":              `"bad source":{}`,
		"empty action":                 `"example/sample":{"action_schemas":{"":{"block":{}}}}`,
		"null action":                  `"example/sample":{"action_schemas":{"sample_item":null}}`,
		"missing action block":         `"example/sample":{"action_schemas":{"sample_item":{}}}`,
		"null resource":                `"example/sample":{"resource_schemas":{"sample_item":null}}`,
		"empty resource":               `"example/sample":{"resource_schemas":{"":{"block":{}}}}`,
		"empty attribute":              `"example/sample":{"provider":{"block":{"attributes":{"":{"type":"string"}}}}}`,
		"empty block name":             `"example/sample":{"provider":{"block":{"block_types":{"":{"nesting_mode":"single","block":{}}}}}}`,
		"attribute and block collide":  `"example/sample":{"provider":{"block":{"attributes":{"same":{"type":"string"}},"block_types":{"same":{"nesting_mode":"single","block":{}}}}}}`,
		"null nested block":            `"example/sample":{"provider":{"block":{"block_types":{"sample":null}}}}`,
		"missing return type":          `"example/sample":{"functions":{"broken":{}}}`,
		"null function":                `"example/sample":{"functions":{"broken":null}}`,
		"null parameter":               `"example/sample":{"functions":{"broken":{"return_type":"string","parameters":[null]}}}}`,
		"null identity member":         `"example/sample":{"resource_schemas":{"sample_item":{"block":{}}},"resource_identity_schemas":{"sample_item":{"attributes":{"id":null}}}}`,
		"untyped identity member":      `"example/sample":{"resource_schemas":{"sample_item":{"block":{}}},"resource_identity_schemas":{"sample_item":{"attributes":{"id":{}}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := load(t, providers); got != nil || !errors.Is(err, invalidSchema) {
				t.Fatalf("invalid snapshot accepted: registry %t, error %v", got != nil, err)
			}
		})
	}
}

func TestRequiredProviderConfiguration(t *testing.T) {
	b, err := compileConfig(&tfjson.SchemaBlock{
		Attributes:   map[string]*tfjson.SchemaAttribute{"region": {AttributeType: cty.String, Required: true}},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"settings": {NestingMode: "list", MinItems: 1, Block: &tfjson.SchemaBlock{}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := ConfigurationKey(schema2Address)
	r := &Registry{types: map[string]*block{key: b, "sample_item": b}}
	for _, tc := range []struct {
		name, key        string
		region, settings cty.Value
		code, attribute  string
	}{
		{"written null", key, cty.NullVal(cty.String), cty.UnknownVal(cty.List(cty.EmptyObject)), "TFCK_SCOPE", ""},
		{"omitted", key, cty.NilVal, cty.UnknownVal(cty.List(cty.EmptyObject)), "TFCK-V002", "region"},
		{"written value", key, cty.StringVal("test"), cty.UnknownVal(cty.List(cty.EmptyObject)), "TFCK_SCOPE", ""},
		{"null block", key, cty.StringVal("test"), cty.NullVal(cty.List(cty.EmptyObject)), "TFCK-V002", "settings"},
		{"resource null", "sample_item", cty.NullVal(cty.String), cty.UnknownVal(cty.List(cty.EmptyObject)), "TFCK-V002", "region"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attrs := map[string]cty.Value{"settings": tc.settings}
			if tc.region != cty.NilVal {
				attrs["region"] = tc.region
			}
			if ds := r.Validate(t.Context(), tc.key, attrs); !slices.ContainsFunc(ds, func(d Diagnostic) bool { return d.Code == tc.code && d.Attribute == tc.attribute }) ||
				tc.code == "TFCK_SCOPE" && slices.ContainsFunc(ds, func(d Diagnostic) bool { return d.Severity == "error" }) {
				t.Fatalf("got %+v; want %s for %q", ds, tc.code, tc.attribute)
			}
		})
	}
	if !isBlockAt(r, key, "settings") || isBlockAt(r, key, "region") || isBlockAt(r, "unregistered", "settings") {
		t.Fatal("block/attribute distinction is wrong")
	}
	b.rpc = func(_ context.Context, _ string, v cty.Value, _ cty.Type, _ bool) []Diagnostic {
		return []Diagnostic{{Code: "TFCK-V010", Severity: "error", Attribute: "region", Message: "Provider rejected this configuration."}}
	}
	attrs := map[string]cty.Value{"region": cty.StringVal("test"), "settings": cty.TupleVal([]cty.Value{cty.EmptyObjectVal})}
	if ds := r.Validate(t.Context(), key, attrs); len(ds) != 1 || ds[0].Code != "TFCK-V010" || ds[0].Attribute != "region" {
		t.Fatalf("live configuration finding: %+v", ds)
	}
}

func TestBlockCardinalityAgainstConcreteCounts(t *testing.T) {
	read := rand.New(rand.NewPCG(41, 51))
	leaf, err := compile(&tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.Number, Required: true}}})
	if err != nil {
		t.Fatal(err)
	}
	instance := func(value cty.Value, sample bool) BlockInstance {
		return BlockInstance{Value: cty.ObjectVal(map[string]cty.Value{"name": value}), Sample: sample}
	}
	for i := range 192 {
		mode := []string{"list", "set", "group", "single"}[i%4]
		f := field{nested: leaf, mode: mode, isBlock: true, ty: cty.List(leaf.ty), min: uint64(read.IntN(3))}
		switch mode {
		case "list", "set":
			if mode == "set" {
				f.ty = cty.Set(leaf.ty)
			}
			if i%3 != 0 {
				f.max = f.min + uint64(read.IntN(4))
			}
		case "group", "single":
			f.ty, f.min, f.max, f.required = leaf.ty, 0, 1, read.IntN(2) == 0
		}
		g := BlockGroup{UnknownCount: read.IntN(2) == 0}
		var known []int
		var unknown int
		for range read.IntN(4) {
			n := read.IntN(3)
			if read.IntN(3) == 0 {
				g.Instances = append(g.Instances, instance(cty.UnknownVal(cty.Number), false))
				unknown++
			} else {
				g.Instances = append(g.Instances, instance(cty.NumberIntVal(int64(n)), false))
				known = append(known, n)
			}
		}
		if g.UnknownCount {
			g.AdditionalMax = 1 + uint64(read.IntN(2))
			g.AdditionalMin = uint64(read.IntN(int(g.AdditionalMax) + 1))
			g.Instances = append(g.Instances, instance(cty.UnknownVal(cty.Number), true))
		}
		valid, invalid := false, false
		lo := f.min
		if f.required {
			lo = 1
		}
		var complete func([]int, int)
		complete = func(values []int, remaining int) {
			if remaining > 0 {
				for n := range 3 + unknown + int(g.AdditionalMax) {
					complete(append(values, n), remaining-1)
				}
				return
			}
			count := uint64(len(values))
			if mode == "set" {
				var seen [8]bool
				count = 0
				for _, n := range values {
					if !seen[n] {
						seen[n] = true
						count++
					}
				}
			}
			if count >= lo && (f.max == 0 || count <= f.max) {
				valid = true
			} else {
				invalid = true
			}
		}
		for n := g.AdditionalMin; n <= g.AdditionalMax; n++ {
			if mode == "set" {
				complete(known, unknown+int(n))
			} else {
				complete(make([]int, len(known)+unknown+int(n)), 0)
			}
		}
		want := ""
		if !valid {
			want = "TFCK-V005"
		} else if invalid {
			want = "TFCK-V008"
		}
		var ds diagnostics
		f.coerceBlocks("entry", g, nil, &ds, false, nil)
		if want == "" && len(ds) != 0 || want != "" && (len(ds) != 1 || ds[0].Code != want || ds[0].Possible) {
			t.Fatalf("case %d %s (%d..%d; %d known + %d unknown + %d..%d additional): got %+v, want %q", i, mode, lo, f.max, len(known), unknown, g.AdditionalMin, g.AdditionalMax, ds, want)
		}
		if len(ds) == 1 && ds[0].Code == "TFCK-V005" && mode == "group" && f.required && ds[0].Expected != "one block" {
			t.Fatalf("required group: %+v", ds)
		}
	}
}

func TestBlockSamplesKeepLabelsAndMarks(t *testing.T) {
	leaf := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.String, Required: true}}}
	b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"entry":  {NestingMode: "map", Block: leaf},
		"single": {NestingMode: "single", Block: leaf},
	}})
	if err != nil {
		t.Fatal(err)
	}
	value := func(name string) cty.Value { return cty.ObjectVal(map[string]cty.Value{"name": cty.StringVal(name)}) }
	attrs := map[string]cty.Value{"entry": cty.DynamicVal, "single": cty.DynamicVal}
	blocks := NestedBlocks{
		"entry": {UnknownCount: true, Instances: []BlockInstance{
			{Value: value("sample"), Label: cty.StringVal("real"), Sample: true},
			{Value: value("unknown"), Label: cty.NullVal(cty.String), Sample: true},
			{Value: value("real item"), Label: cty.StringVal("real")},
			{Value: value("number label"), Label: cty.StringVal("1")},
			{Value: value("unlabeled"), Sample: true},
		}},
		"single": {},
	}
	r := &Registry{types: map[string]*block{"example_item": b}}
	b.rpc = func(_ context.Context, _ string, got cty.Value, _ cty.Type, show bool) []Diagnostic {
		if !show || !got.GetAttr("single").IsNull() {
			t.Errorf("empty optional block or unmarked details: %#v, %t", got, show)
		}
		out := got.GetAttr("entry").AsValueMap()
		if len(out) != 5 || !out["real"].RawEquals(value("real item")) || !out["1"].RawEquals(value("number label")) {
			t.Errorf("sample replaced a real map entry: %#v", out)
		}
		return nil
	}
	if ds := r.ValidateBlocks(t.Context(), "example_item", attrs, blocks); len(ds) != 0 {
		t.Fatalf("valid blocks: %+v", ds)
	}
	delete(blocks, "single")
	blocks["entry"] = BlockGroup{UnknownCount: true, Instances: []BlockInstance{{Sample: true, Value: cty.EmptyObjectVal, Source: 42}, {Value: value("real"), Label: cty.StringVal("real")}}}
	delete(attrs, "single")
	if ds := r.ValidateBlocks(t.Context(), "example_item", attrs, blocks); len(ds) != 1 || ds[0].Code != "TFCK-V002" || !ds[0].Possible || ds[0].Source != 42 {
		t.Fatalf("sample argument should be only possibly missing: %+v", ds)
	}
	f := b.fields["entry"]
	f.max = math.MaxUint64
	var ds diagnostics
	f.coerceBlocks("entry", BlockGroup{Instances: []BlockInstance{{Value: value("real"), Label: cty.StringVal("real")}}, UnknownCount: true, AdditionalMax: math.MaxUint64}, nil, &ds, false, nil)
	if len(ds) != 1 || ds[0].Code != "TFCK-V008" {
		t.Fatalf("overflowing upper bound should defer: %+v", ds)
	}
}

func TestRPCDetailsAndStaticFindings(t *testing.T) {
	b, err := compile(&tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"name":  {AttributeType: cty.String, Optional: true},
		"mode":  {AttributeType: cty.String, Optional: true, Deprecated: true},
		"token": {AttributeType: cty.String, Optional: true, WriteOnly: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"name", "mode"} {
		f := b.fields[name]
		f.documented = &Constraint{Kind: "enum", Values: []string{"good", "better"}}
		b.fields[name] = f
	}
	const resource = "example_item"
	r := &Registry{types: map[string]*block{resource: b}}
	attrs := map[string]cty.Value{"name": cty.StringVal("bad"), "mode": cty.StringVal("bad")}
	for _, secret := range []bool{false, true} {
		b.rpc = func(_ context.Context, _ string, _ cty.Value, _ cty.Type, show bool) []Diagnostic {
			if show == secret {
				t.Error("details policy ignored write-only argument")
			}
			return []Diagnostic{
				rpcDiagnostic(false, tftypes.NewAttributePath().WithAttributeName("name"), "", "", cty.NilVal),
				rpcDiagnostic(true, tftypes.NewAttributePath().WithAttributeName("provider_echo"), "", "", cty.NilVal),
				rpcDiagnostic(true, nil, "", "", cty.NilVal),
			}
		}
		if secret {
			attrs["token"] = cty.StringVal("private")
		}
		ds := r.Validate(t.Context(), resource, attrs)
		var got []string
		for _, d := range ds {
			got = append(got, d.Code+":"+d.Attribute)
		}
		want := []string{"TFCK-V010:", "TFCK-V004:mode", "TFCK-V012:mode", "TFCK-V010:name"}
		if !secret {
			want = append(want, "TFCK-V010:provider_echo")
		}
		if !slices.Equal(got, want) {
			t.Fatalf("secret=%t: got %+v, want %v", secret, ds, want)
		}
	}
}

func TestSchemaConversionsAgreeWithCty(t *testing.T) {
	values := []cty.Value{cty.DynamicVal, cty.NullVal(cty.DynamicPseudoType), cty.NullVal(cty.String), cty.NullVal(cty.EmptyObject), cty.StringVal("7"), cty.StringVal("x"), cty.NumberIntVal(7), cty.False,
		cty.UnknownVal(cty.String), cty.UnknownVal(cty.Number), cty.UnknownVal(cty.EmptyObject), cty.EmptyObjectVal, cty.EmptyTupleVal, cty.StringVal("7").Mark("sensitive")}
	types := []cty.Type{cty.DynamicPseudoType, cty.String, cty.Bool, cty.Number, cty.EmptyObject, cty.List(cty.Number), cty.Set(cty.Number), cty.Map(cty.Number), cty.Object(map[string]cty.Type{"x": cty.Number}), cty.ObjectWithOptionalAttrs(map[string]cty.Type{"x": cty.Number}, []string{"x"})}
	for _, item := range slices.Clone(values) {
		values = append(values, cty.TupleVal([]cty.Value{item}), cty.ObjectVal(map[string]cty.Value{"x": item}), cty.ObjectVal(map[string]cty.Value{"y": item}))
	}
	for _, v := range values {
		for _, ty := range types {
			got, err := convertValue(v, ty)
			want, refErr := convert.Convert(v, ty)
			if (err == nil) != (refErr == nil) || err == nil && !got.RawEquals(want) {
				t.Errorf("convert %#v to %#v: got %#v, %v; want %#v, %v", v, ty, got, err, want, refErr)
			}
		}
	}
	for _, a := range types {
		for _, b := range types {
			if sameType(a, b) != a.Equals(b) {
				t.Errorf("type equality disagrees for %#v and %#v", a, b)
			}
		}
	}
}

func FuzzSchemaSnapshot(f *testing.F) {
	f.Add(`{}`, false)
	f.Add(`"string"`, true)
	f.Add(`["object",{"region":"string"}]`, true)
	f.Add(`["list",null]`, true)
	f.Add(`{"format_version":"1.0","provider_schemas":{}}`, false)
	f.Fuzz(func(t *testing.T, text string, attributeType bool) {
		if len(text) > 4096 {
			return
		}
		if attributeType {
			text = fmt.Sprintf(`{"format_version":"1.0","provider_schemas":{%q:{"provider":{"block":{"attributes":{"name":{"type":%s}}}}}}}`, schema2Address, text)
		}
		got, err := decodeSchemas([]byte(text))
		if (err != nil) == (got != nil) || err != nil && !errors.Is(err, invalidSchema) || got != nil && (got.Schemas == nil || got.Validate() != nil) {
			t.Fatalf("inconsistent schema decoder result: %v", err)
		}
		if err == nil && attributeType {
			// The optimized decoder must interpret a snapshot exactly as tfjson does.
			var want tfjson.ProviderSchemas
			if err := want.UnmarshalJSON([]byte(text)); err != nil {
				t.Fatalf("tfjson rejected an accepted snapshot: %v", err)
			}
			a, b := got.Schemas[schema2Address], want.Schemas[schema2Address]
			if a != nil && b != nil && a.ConfigSchema != nil && b.ConfigSchema != nil && a.ConfigSchema.Block != nil && b.ConfigSchema.Block != nil {
				x, y := a.ConfigSchema.Block.Attributes["name"], b.ConfigSchema.Block.Attributes["name"]
				if x != nil && y != nil && !x.AttributeType.Equals(y.AttributeType) {
					t.Fatal("decoded attribute type differs from tfjson")
				}
			}
		}
	})
}

func isBlockAt(r *Registry, resource string, path ...string) bool {
	block, _ := r.BlockAt(resource, path)
	return block
}
