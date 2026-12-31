package provider

import (
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

func TestMarkSensitive(t *testing.T) {
	b, err := compile(&tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"password": {AttributeType: cty.String, Sensitive: true},
			"input":    {AttributeType: cty.String, WriteOnly: true},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{
			"item": {NestingMode: "list", Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
				"token": {AttributeType: cty.String, Sensitive: true},
				"key":   {AttributeType: cty.String},
			}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := Registry{types: map[string]*block{"example": b}}
	v := cty.UnknownVal(cty.String).Mark("ephemeral")
	for _, name := range []string{"password", "input"} {
		got := r.MarkSensitive("example", name, v)
		if !got.HasMark("sensitive") || !got.HasMark("ephemeral") {
			t.Fatal("lost a mark")
		}
	}
	item := cty.ObjectVal(map[string]cty.Value{"token": v, "key": cty.StringVal("public")})
	got := r.MarkSensitive("example", "item", cty.ListVal([]cty.Value{item})).Index(cty.NumberIntVal(0))
	if !got.GetAttr("token").HasMark("sensitive") || got.GetAttr("key").HasMark("sensitive") {
		t.Fatal("wrong nested marks")
	}
	if got := r.MarkSensitive("example", "item", cty.DynamicVal); !got.ContainsMarked() || marks.Status(got, "sensitive") != "deferred" {
		t.Fatal("unknown container must be redacted without a definite mark")
	}
}
