package main

import (
	"context"
	"os"

	v6 "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6/tf6server"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

type fixtureProvider struct{ v6.ProviderServer }

func (fixtureProvider) GetProviderSchema(context.Context, *v6.GetProviderSchemaRequest) (*v6.GetProviderSchemaResponse, error) {
	return &v6.GetProviderSchemaResponse{
		Provider: &v6.Schema{Block: &v6.SchemaBlock{}},
		ResourceSchemas: map[string]*v6.Schema{"fixture_item": {Block: &v6.SchemaBlock{
			Attributes: []*v6.SchemaAttribute{
				{Name: "label", Type: tftypes.String, Required: true},
				{Name: "extra", Type: tftypes.String, Optional: true},
			},
			BlockTypes: []*v6.SchemaNestedBlock{{TypeName: "settings", Nesting: v6.SchemaNestedBlockNestingModeList, Block: &v6.SchemaBlock{
				Attributes: []*v6.SchemaAttribute{
					{Name: "key", Type: tftypes.String, Optional: true, Sensitive: true},
					{Name: "token", Type: tftypes.String, Optional: true, WriteOnly: true},
				},
			}}},
		}}},
	}, nil
}
func (fixtureProvider) GetResourceIdentitySchemas(context.Context, *v6.GetResourceIdentitySchemasRequest) (*v6.GetResourceIdentitySchemasResponse, error) {
	return &v6.GetResourceIdentitySchemasResponse{}, nil
}
func (fixtureProvider) ValidateResourceConfig(_ context.Context, req *v6.ValidateResourceConfigRequest) (*v6.ValidateResourceConfigResponse, error) {
	result := &v6.ValidateResourceConfigResponse{}
	schema, _ := (fixtureProvider{}).GetProviderSchema(nil, nil)
	v, err := req.Config.Unmarshal(schema.ResourceSchemas["fixture_item"].ValueType())
	if err != nil {
		return nil, err
	}
	var attrs map[string]tftypes.Value
	if err := v.As(&attrs); err != nil {
		return nil, err
	}
	var label string
	if err := attrs["label"].As(&label); err != nil {
		return nil, err
	}
	if label == "abort" {
		os.Exit(1)
	}
	if label != "ok" {
		result.Diagnostics = []*v6.Diagnostic{{Severity: v6.DiagnosticSeverityError, Summary: label, Detail: v.String(), Attribute: tftypes.NewAttributePath().WithAttributeName("label")}}
	}
	return result, nil
}

func main() {
	if tf6server.Serve("registry.terraform.io/example/fixture", func() v6.ProviderServer { return fixtureProvider{} }) != nil {
		os.Exit(1)
	}
}
