package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
)

func TestSchemaDecodeParity(t *testing.T) {
	var attrs []string
	for i := range 140 {
		attrs = append(attrs, fmt.Sprintf(`"attr_%d":{"type":["object",{"field_%d":"number"}],"optional":true}`, i, i))
	}
	attrs = append(attrs, `"again":{"type":["object",{"field_0":"number"}]}`,
		`"nested":{"type":["list",["object",{"deeply_nested_attribute":["map",["list","bool"]]}]]}`)
	document := `{"format_version":"1.0","provider_schemas":{"example":{"resource_schemas":{"item":{"block":{"attributes":{` + strings.Join(attrs, ",") + `}}}}}}}`
	for _, tc := range []struct {
		name, input string
		valid       bool
	}{
		{"many types", document, true},
		{"malformed type", strings.Replace(document, `"number"`, `"invalid"`, 1), false},
		{"unknown format", strings.Replace(document, "1.0", "2.0", 1), false},
		{"missing schemas", `{"format_version":"1.0"}`, false},
		{"trailing input", document + "{}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.input)
			var want tfjson.ProviderSchemas
			valid := json.Unmarshal(raw, &want) == nil && want.Schemas != nil
			got, err := decodeSchemas(raw)
			if valid != tc.valid || (err == nil) != valid || (valid && !reflect.DeepEqual(got, &want)) {
				t.Fatal("schema decoding diverged from terraform-json")
			}
		})
	}
}

// Exercise a broad schema without committing a provider's descriptions or
// depending on an installed plugin. Build the fixture outside the timed loop.
func BenchmarkLargeSchema(b *testing.B) {
	var attrs, resources []string
	types := []string{`"string"`, `"number"`, `"bool"`, `"string"`, `["list","string"]`}
	for i := range 40 {
		attrs = append(attrs, fmt.Sprintf(`"attr_%d":{"optional":true,"type":%s,"description":"A representative field."}`, i, types[i%len(types)]))
	}
	block := `{"block":{"attributes":{` + strings.Join(attrs, ",") + `}}}`
	for i := range 1000 {
		resources = append(resources, fmt.Sprintf(`"example_%d":%s`, i, block))
	}
	data := []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"resource_schemas":{` + strings.Join(resources, ",") + `}}}}`)
	path := filepath.Join(b.TempDir(), "schema.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		b.Fatal(err)
	}
	load := func(b *testing.B) *Registry {
		r, err := Load(path, "")
		if err != nil || len(r.types) != len(resources)+3 { // The provider configuration and two built-in types.
			b.Fatal("schema load failed")
		}
		return r
	}
	b.Run("Load", func(b *testing.B) {
		b.SetBytes(int64(len(data)))
		b.ReportAllocs()
		for b.Loop() {
			load(b)
		}
	})
	b.Run("Validate", func(b *testing.B) {
		r := load(b)
		attrs := map[string]cty.Value{"attr_0": cty.StringVal("value"), "attr_1": cty.NumberIntVal(3)}
		b.ReportAllocs()
		for b.Loop() {
			if ds := r.Validate(b.Context(), "example_500", attrs); len(ds) > 0 {
				b.Fatal(ds)
			}
		}
	})
}
