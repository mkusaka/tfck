package provider

import (
	"math"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/zclconf/go-cty/cty"
)

func TestLimitsFromSource(t *testing.T) {
	names := []string{"size", "kind", "odd", "local", "any", "name", "prefix", "port", "days", "image", "snapshot"}
	limits := map[string][]source.Limit{
		"size":   {{Kind: "enum", Values: []string{"s", "m"}}},
		"kind":   {{Kind: "enum", Values: []string{"A", "B"}, IgnoreCase: true}, {Kind: "required_with", Fields: []string{"days"}}},
		"name":   {{Kind: "length_range", Min: 1, Max: 64}, {Kind: "regex", Pattern: "^a"}},
		"prefix": {{Kind: "conflicts_with", Fields: []string{"name"}}},
		"port":   {{Kind: "integer_range", Min: 1, Max: 65535}},
		"days":   {{Kind: "integer_range", Min: -1, Max: math.MaxInt64}},
		"image":  {{Kind: "exactly_one_of", Fields: []string{"snapshot"}}},
	}
	attrs := map[string]*tfjson.SchemaAttribute{}
	for _, name := range names {
		attrs[name] = &tfjson.SchemaAttribute{AttributeType: cty.String, Optional: true}
	}
	attrs["port"].AttributeType, attrs["days"].AttributeType = cty.Number, cty.Number
	compiled, err := compile(&tfjson.SchemaBlock{Attributes: attrs})
	if err != nil {
		t.Fatal(err)
	}
	key := ResourceKey("registry.terraform.io/hashicorp/x", "x_disk")
	r := &Registry{types: map[string]*block{key: compiled}}
	r.WithSource(SourceFacts{Types: map[string]source.Facts{key: {Limits: limits}}})
	image := cty.StringVal("i")
	for _, tc := range []struct {
		attrs map[string]cty.Value
		want  string
	}{
		{map[string]cty.Value{"image": image}, ""},
		{map[string]cty.Value{"image": image, "size": cty.StringVal("m"), "kind": cty.StringVal("b"), "name": cty.StringVal("abc"), "port": cty.NumberIntVal(80)}, ""},
		{map[string]cty.Value{"image": image, "size": cty.StringVal("M")}, "size"},
		{map[string]cty.Value{"image": image, "name": cty.StringVal("b")}, "name"},
		{map[string]cty.Value{"image": image, "port": cty.NumberIntVal(0)}, "port"},
		{map[string]cty.Value{"image": image, "days": cty.NumberIntVal(1)}, "kind"},
		{map[string]cty.Value{"image": image, "size": cty.UnknownVal(cty.String)}, ""},
		{map[string]cty.Value{"image": cty.UnknownVal(cty.String)}, ""},
		{map[string]cty.Value{"image": image, "snapshot": image}, "exactly"},
		{map[string]cty.Value{}, "exactly"},
		{map[string]cty.Value{"image": image, "name": cty.StringVal("a"), "prefix": cty.StringVal("a")}, "conflicts"},
	} {
		ds := r.Validate(t.Context(), key, tc.attrs)
		if tc.want == "" && len(ds) != 0 || tc.want != "" && (len(ds) != 1 || ds[0].Code != "TFCK-V007" || !strings.Contains(ds[0].Attribute+" "+ds[0].Message, tc.want)) {
			t.Errorf("%v: %+v", tc.attrs, ds)
		}
	}
}
