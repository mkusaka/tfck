package main

import (
	"context"
	"errors"
	"math/big"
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

var probeSchema = &v6.Schema{Block: &v6.SchemaBlock{
	Attributes: []*v6.SchemaAttribute{
		{Name: "delay", Type: tftypes.Number, Optional: true},
		{Name: "gate", Type: tftypes.String, Required: true},
		{Name: "label", Type: tftypes.String, Optional: true},
		{Name: "other", Type: tftypes.String, Optional: true},
	},
	BlockTypes: []*v6.SchemaNestedBlock{{TypeName: "rule", Nesting: v6.SchemaNestedBlockNestingModeList, Block: ruleBlock}},
}}

func (fixtureProvider) GetProviderSchema(context.Context, *v6.GetProviderSchemaRequest) (*v6.GetProviderSchemaResponse, error) {
	return &v6.GetProviderSchemaResponse{
		Provider: &v6.Schema{Block: &v6.SchemaBlock{}},
		ResourceSchemas: map[string]*v6.Schema{
			"fixture_item": {Block: &v6.SchemaBlock{
				Attributes: []*v6.SchemaAttribute{
					{Name: "label", Type: tftypes.String, Required: true},
					{Name: "extra", Type: tftypes.String, Optional: true},
				},
				BlockTypes: []*v6.SchemaNestedBlock{{TypeName: "settings", Nesting: v6.SchemaNestedBlockNestingModeList, Block: &v6.SchemaBlock{
					Attributes: []*v6.SchemaAttribute{
						{Name: "key", Type: tftypes.String, Optional: true, Sensitive: true},
						{Name: "token", Type: tftypes.String, Optional: true, WriteOnly: true},
						{Name: "note", Type: tftypes.String, Optional: true},
					},
				}}},
			}},
			"fixture_rules": rulesSchema,
			"fixture_probe": probeSchema,
		},
	}, nil
}
func (fixtureProvider) GetResourceIdentitySchemas(context.Context, *v6.GetResourceIdentitySchemasRequest) (*v6.GetResourceIdentitySchemasResponse, error) {
	return &v6.GetResourceIdentitySchemasResponse{}, nil
}
func (fixtureProvider) ValidateResourceConfig(_ context.Context, req *v6.ValidateResourceConfigRequest) (*v6.ValidateResourceConfigResponse, error) {
	switch req.TypeName {
	case "fixture_rules":
		return validateRules(req.Config)
	case "fixture_probe":
		return validateProbe(req)
	}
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

func validateProbe(req *v6.ValidateResourceConfigRequest) (*v6.ValidateResourceConfigResponse, error) {
	v, err := req.Config.Unmarshal(probeSchema.ValueType())
	if err != nil {
		return nil, err
	}
	var attrs map[string]tftypes.Value
	if err := v.As(&attrs); err != nil {
		return nil, err
	}
	var gate string
	if err := attrs["gate"].As(&gate); err != nil {
		return nil, err
	}
	result := &v6.ValidateResourceConfigResponse{}
	reject := func(name string) {
		result.Diagnostics = append(result.Diagnostics, &v6.Diagnostic{Severity: v6.DiagnosticSeverityError, Summary: "private provider detail", Attribute: tftypes.NewAttributePath().WithAttributeName(name)})
	}
	if gate == "baseline" {
		reject("delay")
	}
	if gate == "nested" {
		var rules []tftypes.Value
		var sample map[string]tftypes.Value
		if attrs["rule"].As(&rules) != nil || len(rules) != 2 || rules[1].As(&sample) != nil || sample["cidr"].IsKnown() {
			return nil, errors.New("missing static and representative blocks")
		}
	}
	if attrs["other"].IsKnown() || gate == "relaxed" {
		return result, nil
	}
	if a := attrs["delay"]; a.IsKnown() && !a.IsNull() {
		var delay big.Float
		if err := a.As(&delay); err != nil {
			return nil, err
		}
		if delay.Sign() < 0 || delay.Cmp(big.NewFloat(900)) > 0 {
			if gate == "other" {
				reject("gate")
			} else {
				reject("delay")
			}
		}
	}
	if a := attrs["label"]; a.IsKnown() && !a.IsNull() {
		var label string
		if err := a.As(&label); err != nil {
			return nil, err
		}
		if label != "ok" {
			reject("label")
		}
	}
	return result, nil
}

func main() {
	if tf6server.Serve("registry.terraform.io/example/fixture", func() v6.ProviderServer { return fixtureProvider{} }) != nil {
		os.Exit(1)
	}
}
