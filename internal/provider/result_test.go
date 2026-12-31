package provider

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

func TestSingleBlockResult(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"resource_schemas":{"example_item":{"block":{"block_types":{
		"timeouts":{"nesting_mode":"single","block":{"attributes":{"create":{"type":"string","optional":true},"token":{"type":"string","computed":true}},
			"block_types":{"retry":{"nesting_mode":"single","block":{"attributes":{"max":{"type":"number","optional":true}}}}}}}}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Load(path, "")
	if err != nil {
		t.Fatal(err)
	}
	block := cty.ObjectVal(map[string]cty.Value{"create": cty.StringVal("5m"), "retry": cty.TupleVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{"max": cty.NumberIntVal(3)})})})
	got := r.ResultValue("example_item", "timeouts", cty.TupleVal([]cty.Value{block}))
	if !got.Type().IsObjectType() || !got.GetAttr("create").RawEquals(cty.StringVal("5m")) || got.GetAttr("token").IsKnown() || !got.GetAttr("retry").GetAttr("max").RawEquals(cty.NumberIntVal(3)) {
		t.Fatalf("%#v", got)
	}
	if got := r.ResultValue("example_item", "timeouts", cty.EmptyTupleVal); !got.IsNull() {
		t.Fatalf("%#v", got)
	}
}
