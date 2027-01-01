package provider

import (
	"testing"

	"github.com/mkusaka/tfck/internal/marks"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
)

func TestSnapshotWithUnknownOptionalAttribute(t *testing.T) {
	_, err := decodeSchemas([]byte(`{"format_version":"1.0","provider_schemas":{"example/sample":{"provider":{"block":{"attributes":{"x":{"type":["object",{},["missing"]]}}}}}}}`))
	if err != invalidSchema {
		t.Fatalf("got %v, want an invalid schema", err)
	}
}

func TestWriteOnlyInMap(t *testing.T) {
	b, err := compile(&tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"m": {Optional: true, AttributeNestedType: &tfjson.SchemaNestedAttributeType{NestingMode: "map", Attributes: map[string]*tfjson.SchemaAttribute{"token": {Optional: true, WriteOnly: true, AttributeType: cty.String}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	r := &Registry{types: map[string]*block{"sample_item": b}}
	input := func(token cty.Value) cty.Value {
		return cty.ObjectVal(map[string]cty.Value{"a": cty.ObjectVal(map[string]cty.Value{"token": token})})
	}
	for _, token := range []cty.Value{cty.StringVal("x"), cty.StringVal("x").Mark("ephemeral")} {
		got := r.ResultValue("sample_item", "m", input(token))
		if got.IsWhollyKnown() && got.ContainsMarked() || !got.Index(cty.StringVal("a")).GetAttr("token").IsNull() {
			t.Errorf("the result of %#v is %#v, want no token", token, got)
		}
	}
	ephemeral := input(cty.StringVal("x").Mark("ephemeral"))
	if ds := r.EphemeralDiagnostics("sample_item", map[string]cty.Value{"m": ephemeral}, nil); len(ds) != 0 {
		t.Errorf("a write-only argument gives %v", ds)
	}
	ds := r.EphemeralDiagnostics("sample_item", map[string]cty.Value{"m": marks.Maybe(ephemeral, "ephemeral")}, nil)
	if len(ds) != 1 || ds[0].Severity != "deferred" {
		t.Errorf("a collection that may be ephemeral gives %v, want a check that is not done", ds)
	}
}
