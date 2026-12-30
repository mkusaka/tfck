package main

import (
	"context"
	"errors"
	"os"

	v6 "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6/tf6server"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

type fixtureProvider struct{ v6.ProviderServer }

var ruleBlock = &v6.SchemaBlock{
	Attributes: []*v6.SchemaAttribute{{Name: "cidr", Type: tftypes.String, Required: true}},
}

var rulesSchema = &v6.Schema{Block: &v6.SchemaBlock{BlockTypes: []*v6.SchemaNestedBlock{
	{TypeName: "ingress", Nesting: v6.SchemaNestedBlockNestingModeList, Block: ruleBlock},
	{TypeName: "unordered", Nesting: v6.SchemaNestedBlockNestingModeSet, Block: ruleBlock},
	{TypeName: "labeled", Nesting: v6.SchemaNestedBlockNestingModeMap, Block: ruleBlock},
	{TypeName: "single", Nesting: v6.SchemaNestedBlockNestingModeSingle, Block: ruleBlock},
}}}

func (fixtureProvider) GetProviderSchema(context.Context, *v6.GetProviderSchemaRequest) (*v6.GetProviderSchemaResponse, error) {
	return &v6.GetProviderSchemaResponse{
		Provider: &v6.Schema{Block: &v6.SchemaBlock{}},
		ResourceSchemas: map[string]*v6.Schema{
			"fixture_item": {Block: &v6.SchemaBlock{
				Attributes: []*v6.SchemaAttribute{{Name: "label", Type: tftypes.String, Required: true}},
			}},
			"fixture_rules": rulesSchema,
		},
	}, nil
}
func (fixtureProvider) GetResourceIdentitySchemas(context.Context, *v6.GetResourceIdentitySchemasRequest) (*v6.GetResourceIdentitySchemasResponse, error) {
	return &v6.GetResourceIdentitySchemasResponse{}, nil
}
func (fixtureProvider) ValidateResourceConfig(_ context.Context, req *v6.ValidateResourceConfigRequest) (*v6.ValidateResourceConfigResponse, error) {
	if req.TypeName == "fixture_rules" {
		return validateRules(req.Config)
	}
	result := &v6.ValidateResourceConfigResponse{}
	v, err := req.Config.Unmarshal(tftypes.Object{AttributeTypes: map[string]tftypes.Type{"label": tftypes.String}})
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
		result.Diagnostics = []*v6.Diagnostic{{Severity: v6.DiagnosticSeverityError, Summary: label, Attribute: tftypes.NewAttributePath().WithAttributeName("label")}}
	}
	return result, nil
}

func validateRules(config *v6.DynamicValue) (*v6.ValidateResourceConfigResponse, error) {
	result := &v6.ValidateResourceConfigResponse{}
	v, err := config.Unmarshal(rulesSchema.ValueType())
	if err != nil {
		return nil, err
	}
	var attrs map[string]tftypes.Value
	if err := v.As(&attrs); err != nil {
		return nil, err
	}
	var rules []tftypes.Value
	if err := attrs["ingress"].As(&rules); err != nil {
		return nil, err
	}
	if len(rules) > 1 {
		var unordered []tftypes.Value
		var labels, single, sample map[string]tftypes.Value
		if attrs["unordered"].As(&unordered) != nil || len(unordered) != 1 ||
			attrs["labeled"].As(&labels) != nil || len(labels) != 2 || labels["static"].As(&single) != nil ||
			attrs["single"].As(&single) != nil || rules[1].As(&sample) != nil {
			return nil, errors.New("unexpected nested configuration shape")
		}
		known := sample["cidr"].IsKnown()
		if single["cidr"].IsKnown() != known || known && labels["concrete"].Type() == nil {
			return nil, errors.New("lost representative value or label")
		}
		path := tftypes.NewAttributePath().WithAttributeName("ingress")
		result.Diagnostics = []*v6.Diagnostic{
			{Severity: v6.DiagnosticSeverityError},
			{Severity: v6.DiagnosticSeverityError, Attribute: path},
		}
		if !known {
			result.Diagnostics = append(result.Diagnostics, &v6.Diagnostic{
				Severity: v6.DiagnosticSeverityError, Attribute: path.WithElementKeyInt(1).WithAttributeName("cidr"),
			})
		}
	}
	return result, nil
}

func main() {
	if tf6server.Serve("registry.terraform.io/example/fixture", func() v6.ProviderServer { return fixtureProvider{} }) != nil {
		os.Exit(1)
	}
}
