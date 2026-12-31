package main

import (
	"context"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"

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

func isPreview() bool {
	return strings.HasPrefix(filepath.Base(os.Args[0]), "terraform-provider-preview_")
}

func (fixtureProvider) GetProviderSchema(context.Context, *v6.GetProviderSchemaRequest) (*v6.GetProviderSchemaResponse, error) {
	schema := &v6.GetProviderSchemaResponse{
		Provider: fixtureConfig,
		Functions: map[string]*v6.Function{"label": {
			Parameters: []*v6.FunctionParameter{{Name: "value", Type: tftypes.String}},
			Return:     &v6.FunctionReturn{Type: tftypes.String},
		}},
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
	}
	schema.DataSourceSchemas = map[string]*v6.Schema{"fixture_item": schema.ResourceSchemas["fixture_item"]}
	switch executable := filepath.Base(os.Args[0]); {
	case strings.HasPrefix(executable, "terraform-provider-fallback_first_"):
		delete(schema.ResourceSchemas, "fixture_rules")
		delete(schema.ResourceSchemas, "fixture_probe")
	case strings.HasPrefix(executable, "terraform-provider-fallback_second_"):
		delete(schema.ResourceSchemas, "fixture_rules")
		delete(schema.ResourceSchemas, "fixture_item")
	case isPreview():
		block := schema.ResourceSchemas["fixture_item"].Block
		block.Attributes = append(block.Attributes, &v6.SchemaAttribute{Name: "preview", Type: tftypes.Bool, Optional: true})
		schema.EphemeralResourceSchemas = schema.DataSourceSchemas
	}
	return schema, nil
}

var fixtureConfig = &v6.Schema{Block: &v6.SchemaBlock{Attributes: []*v6.SchemaAttribute{
	{Name: "region", Type: tftypes.String, Required: true},
	{Name: "left", Type: tftypes.Bool, Optional: true},
	{Name: "right", Type: tftypes.Bool, Optional: true},
	{Name: "secret", Type: tftypes.String, Sensitive: true, Optional: true},
}}}

func (fixtureProvider) ValidateProviderConfig(_ context.Context, req *v6.ValidateProviderConfigRequest) (*v6.ValidateProviderConfigResponse, error) {
	v, err := req.Config.Unmarshal(fixtureConfig.ValueType())
	if err != nil {
		return nil, err
	}
	var attrs map[string]tftypes.Value
	if err := v.As(&attrs); err != nil {
		return nil, err
	}
	r := &v6.ValidateProviderConfigResponse{}
	if attrs["region"].IsKnown() && !attrs["left"].IsNull() && !attrs["right"].IsNull() {
		r.Diagnostics = []*v6.Diagnostic{{Severity: v6.DiagnosticSeverityError, Summary: "Conflicting fixture flags", Detail: v.String(), Attribute: tftypes.NewAttributePath().WithAttributeName("right")}}
	}
	return r, nil
}

func (fixtureProvider) CallFunction(_ context.Context, req *v6.CallFunctionRequest) (*v6.CallFunctionResponse, error) {
	if req.Name != "label" || len(req.Arguments) != 1 {
		return nil, errors.New("unexpected fixture function call")
	}
	return &v6.CallFunctionResponse{Result: req.Arguments[0]}, nil
}

func (fixtureProvider) GetResourceIdentitySchemas(context.Context, *v6.GetResourceIdentitySchemasRequest) (*v6.GetResourceIdentitySchemasResponse, error) {
	return &v6.GetResourceIdentitySchemasResponse{IdentitySchemas: map[string]*v6.ResourceIdentitySchema{
		"fixture_item": {IdentityAttributes: []*v6.ResourceIdentitySchemaAttribute{
			{Name: "id", Type: tftypes.String, RequiredForImport: true},
			{Name: "region", Type: tftypes.String, OptionalForImport: true},
		}},
	}}, nil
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
	if label != "ok" && !(isPreview() && label == "preview") {
		result.Diagnostics = []*v6.Diagnostic{{Severity: v6.DiagnosticSeverityError, Summary: label, Detail: v.String(), Attribute: tftypes.NewAttributePath().WithAttributeName("label")}}
	}
	return result, nil
}

func (p fixtureProvider) ValidateDataResourceConfig(ctx context.Context, req *v6.ValidateDataResourceConfigRequest) (*v6.ValidateDataResourceConfigResponse, error) {
	result, err := p.ValidateResourceConfig(ctx, &v6.ValidateResourceConfigRequest{TypeName: req.TypeName, Config: req.Config})
	if err != nil {
		return nil, err
	}
	return &v6.ValidateDataResourceConfigResponse{Diagnostics: result.Diagnostics}, nil
}

func (p fixtureProvider) ValidateEphemeralResourceConfig(ctx context.Context, req *v6.ValidateEphemeralResourceConfigRequest) (*v6.ValidateEphemeralResourceConfigResponse, error) {
	result, err := p.ValidateResourceConfig(ctx, &v6.ValidateResourceConfigRequest{TypeName: req.TypeName, Config: req.Config})
	if err != nil {
		return nil, err
	}
	return &v6.ValidateEphemeralResourceConfigResponse{Diagnostics: result.Diagnostics}, nil
}

func (fixtureProvider) ImportResourceState(_ context.Context, req *v6.ImportResourceStateRequest) (*v6.ImportResourceStateResponse, error) {
	result := &v6.ImportResourceStateResponse{}
	reject := func(summary, detail string) {
		result.Diagnostics = []*v6.Diagnostic{{Severity: v6.DiagnosticSeverityError, Summary: summary, Detail: detail}}
	}
	switch id := req.ID; {
	case id == "crash":
		os.Exit(1)
	case id == "unconfigured":
		reject("Provider not configured", "")
	case !strings.Contains(id, "/"):
		reject("Unexpected import ID", "expected GROUP/NAME, got "+id)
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
		var entry map[string]tftypes.Value
		var cidr string
		if rules[1].As(&entry) == nil && entry["cidr"].As(&cidr) == nil && cidr == "locate" {
			p := tftypes.NewAttributePath()
			for _, path := range []*tftypes.AttributePath{
				p.WithAttributeName("ingress").WithElementKeyInt(1),
				p.WithAttributeName("labeled").WithElementKeyString("chosen"),
				p.WithAttributeName("unordered").WithElementKeyInt(1),
			} {
				result.Diagnostics = append(result.Diagnostics, &v6.Diagnostic{Severity: v6.DiagnosticSeverityError, Attribute: path.WithAttributeName("cidr")})
			}
			return result, nil
		}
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
	if gate == "pair" && (!attrs["delay"].IsKnown() || !attrs["delay"].IsNull()) && attrs["label"].IsNull() {
		reject("delay") // An unknown argument counts as set.
		return result, nil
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
