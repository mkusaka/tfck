package provider

import (
	"context"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/zclconf/go-cty/cty"
)

func TestRPCDetailsVisibility(t *testing.T) {
	child := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"key": {AttributeType: cty.String, Sensitive: true}, "token": {AttributeType: cty.String, WriteOnly: true}, "public": {AttributeType: cty.String},
	}}
	for _, mode := range []tfjson.SchemaNestingMode{"single", "list", "set", "map"} {
		var maxItems uint64
		if mode == "set" {
			maxItems = 1
		}
		b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
			"nested": {NestingMode: mode, Block: child, MaxItems: maxItems},
		}})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			field string
			value cty.Value
			show  bool
		}{
			{"key", cty.NullVal(cty.String), true},
			{"key", cty.StringVal("private"), false},
			{"token", cty.StringVal("private"), false},
			{"public", cty.StringVal("private").Mark("sensitive"), false},
			{"public", cty.NullVal(cty.String).Mark("ephemeral"), false},
			{"public", cty.StringVal("public"), true},
		} {
			obj := cty.ObjectVal(map[string]cty.Value{tc.field: tc.value})
			nested := obj
			switch mode {
			case "list", "set":
				nested = cty.TupleVal([]cty.Value{obj})
			case "map":
				nested = cty.ObjectVal(map[string]cty.Value{"entry": obj})
			}
			attrs := map[string]cty.Value{"nested": nested}
			var calls int
			b.rpc = func(_ context.Context, _ string, config cty.Value, _ cty.Type, show bool) []Diagnostic {
				calls++
				if show != tc.show || config.ContainsMarked() {
					t.Fatalf("%s.%s: incorrect RPC visibility", mode, tc.field)
				}
				return nil
			}
			item := BlockInstance{Value: obj}
			if mode == "map" {
				item.Label = cty.StringVal("entry")
			}
			if ds := b.validate(t.Context(), "example", attrs, nil); len(ds) > 0 {
				t.Fatal(ds)
			}
			if ds := b.validate(t.Context(), "example", attrs, NestedBlocks{"nested": {Instances: []BlockInstance{item}}}); len(ds) > 0 || calls != 2 {
				t.Fatalf("%s.%s: RPC not dispatched (%v)", mode, tc.field, ds)
			}
		}
	}
}

func TestRPCDetailsForDroppedNestedInputs(t *testing.T) {
	child := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"key": {AttributeType: cty.String, Sensitive: true},
	}}
	b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"single":  {NestingMode: "single", Block: child},
		"labeled": {NestingMode: "map", Block: child},
	}})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	b.rpc = func(_ context.Context, _ string, config cty.Value, _ cty.Type, show bool) []Diagnostic {
		calls++
		if show || config.ContainsMarked() {
			t.Fatal("discarded input let RPC details through")
		}
		return nil
	}
	blocks := NestedBlocks{
		"single": {UnknownCount: true, Instances: []BlockInstance{
			{Value: cty.EmptyObjectVal},
			{Value: cty.ObjectVal(map[string]cty.Value{"key": cty.StringVal("private")}), Sample: true},
		}},
		"labeled": {Instances: []BlockInstance{{Value: cty.EmptyObjectVal, Label: cty.StringVal("private").Mark("sensitive")}}},
	}
	for name, group := range blocks {
		b.validate(t.Context(), "example", map[string]cty.Value{name: cty.DynamicVal}, NestedBlocks{name: group})
	}
	if calls != len(blocks) {
		t.Fatal("RPC not dispatched")
	}
}

func TestMarkedRPCPathCannotEchoValue(t *testing.T) {
	const marker = "fixture_private_key"
	b, err := compile(&tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"secret":  {AttributeType: cty.String},
		"entries": {AttributeType: cty.List(cty.Object(map[string]cty.Type{"public": cty.String}))},
	}})
	if err != nil {
		t.Fatal(err)
	}
	b.rpc = func(_ context.Context, _ string, _ cty.Value, _ cty.Type, show bool) []Diagnostic {
		if show {
			t.Fatal("marked configuration was visible")
		}
		entry := tftypes.NewAttributePath().WithAttributeName("entries").WithElementKeyInt(0)
		return []Diagnostic{
			rpcDiagnostic(false, entry.WithAttributeName(marker), marker, marker, cty.NilVal),
			rpcDiagnostic(false, entry.WithAttributeName("public"), marker, marker, cty.NilVal),
		}
	}
	r := Registry{types: map[string]*block{"example": b}}
	for _, mark := range []string{"sensitive", "ephemeral"} {
		ds := r.Validate(t.Context(), "example", map[string]cty.Value{"secret": cty.StringVal(marker).Mark(mark)})
		if len(ds) != 2 || ds[0].Attribute != "" || ds[0].Severity != "error" || ds[1].Attribute != "entries.public" {
			t.Fatalf("expected generic and schema-addressed errors: %v", ds)
		}
		for _, d := range ds {
			if strings.Contains(d.Message, marker) || d.Details != (Details{}) {
				t.Fatal("marked value reached diagnostic output")
			}
		}
	}
}

func TestSchemaAndCatalogDetails(t *testing.T) {
	b, err := compile(&tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"delay": {AttributeType: cty.Number}, "label": {AttributeType: cty.String},
		"secret": {AttributeType: cty.String, Sensitive: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := Registry{types: map[string]*block{"example": b}}
	d := r.Validate(t.Context(), "example", map[string]cty.Value{"dealy": cty.NumberIntVal(1), "delay": cty.StringVal("bad")})
	if len(d) != 2 || d[0].Suggestion != "delay" || d[0].Actual != "1" || !strings.Contains(d[0].Expected, "delay") || d[1].Expected != "number" || d[1].Actual != `"bad"` {
		t.Fatal(d)
	}
	if d := r.Validate(t.Context(), "example", map[string]cty.Value{"not.a.path": cty.True}); len(d) != 1 || d[0].Message != "Unsupported provider argument or block." {
		t.Fatal(d)
	}
	r.rules = map[string]map[string][]Constraint{"example": {
		"delay":  {{Kind: "integer_range", Min: 0, Max: 900}},
		"label":  {{Kind: "enum", Values: []string{"allowed"}}},
		"secret": {{Kind: "enum", Values: []string{"allowed"}}},
	}}
	attrs := map[string]cty.Value{"delay": cty.NumberIntVal(901), "label": cty.StringVal("wrong"), "secret": cty.StringVal("private_marker")}
	d = r.Validate(t.Context(), "example", attrs)
	if len(d) != 3 || d[0].Expected != "integer between 0 and 900" || d[0].Actual != "901" || !strings.Contains(d[1].Expected, `"allowed"`) || d[1].Actual != `"wrong"` || d[2].Actual != "" {
		t.Fatal(d)
	}
	for _, mark := range []string{"sensitive", "ephemeral"} {
		attrs["label"] = attrs["label"].Mark(mark)
		if d := r.Validate(t.Context(), "example", attrs); len(d) != 3 || d[1].Actual != "" {
			t.Fatal(d)
		}
	}
	attrs["label"], attrs["secret"], attrs["delay"] = cty.StringVal("allowed"), cty.StringVal("allowed"), cty.NumberIntVal(900)
	if d := r.Validate(t.Context(), "example", attrs); len(d) > 0 {
		t.Fatal(d)
	}
}
