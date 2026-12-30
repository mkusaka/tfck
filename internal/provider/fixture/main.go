package main

import (
	"context"
	"math/big"
	"os"

	v6 "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6/tf6server"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

type fixtureProvider struct{ v6.ProviderServer }

var probeTypes = map[string]tftypes.Type{
	"delay": tftypes.Number,
	"gate":  tftypes.String,
	"label": tftypes.String,
	"other": tftypes.String,
}

func (fixtureProvider) GetProviderSchema(context.Context, *v6.GetProviderSchemaRequest) (*v6.GetProviderSchemaResponse, error) {
	return &v6.GetProviderSchemaResponse{
		Provider: &v6.Schema{Block: &v6.SchemaBlock{}},
		ResourceSchemas: map[string]*v6.Schema{
			"fixture_item": {Block: &v6.SchemaBlock{Attributes: []*v6.SchemaAttribute{{Name: "label", Type: tftypes.String, Required: true}}}},
			"fixture_probe": {Block: &v6.SchemaBlock{Attributes: []*v6.SchemaAttribute{
				{Name: "delay", Type: tftypes.Number, Optional: true},
				{Name: "gate", Type: tftypes.String, Required: true},
				{Name: "label", Type: tftypes.String, Optional: true},
				{Name: "other", Type: tftypes.String, Optional: true},
			}}},
		},
	}, nil
}
func (fixtureProvider) GetResourceIdentitySchemas(context.Context, *v6.GetResourceIdentitySchemasRequest) (*v6.GetResourceIdentitySchemasResponse, error) {
	return &v6.GetResourceIdentitySchemasResponse{}, nil
}
func (fixtureProvider) ValidateResourceConfig(_ context.Context, req *v6.ValidateResourceConfigRequest) (*v6.ValidateResourceConfigResponse, error) {
	if req.TypeName == "fixture_probe" {
		return validateProbe(req)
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

func validateProbe(req *v6.ValidateResourceConfigRequest) (*v6.ValidateResourceConfigResponse, error) {
	v, err := req.Config.Unmarshal(tftypes.Object{AttributeTypes: probeTypes})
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
