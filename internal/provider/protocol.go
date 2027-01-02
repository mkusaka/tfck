package provider

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/go-plugin"
	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/mkusaka/tfck/internal/provider/tfplugin5"
	"github.com/mkusaka/tfck/internal/provider/tfplugin6"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Protocols 5 and 6 have the same messages for most purposes, but their
// generated types are distinct. What follows turns both into the same schema.

// providerSchema has the parts of the schema of a provider that are checked.
type providerSchema struct {
	Provider                                                    tfjson.Schema
	ResourceTypes, DataSources, EphemeralResourceTypes, Actions map[string]tfjson.Schema
	Functions                                                   map[string]*tfjson.FunctionSignature
}

// clientPlugin hands out the connection, which serves either protocol.
type clientPlugin struct{ plugin.NetRPCUnsupportedPlugin }

func (clientPlugin) GRPCServer(*plugin.GRPCBroker, *grpc.Server) error {
	return errors.ErrUnsupported
}

func (clientPlugin) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return c, nil
}

var errUnknownStep = errors.New("unknown step in an attribute path")

func wireAttribute(a interface {
	GetType() []byte
	GetDescription() string
	GetRequired() bool
	GetOptional() bool
	GetComputed() bool
	GetSensitive() bool
	GetDeprecated() bool
	GetWriteOnly() bool
}, kind fmt.Stringer) (*tfjson.SchemaAttribute, error) {
	out := &tfjson.SchemaAttribute{
		Description: a.GetDescription(), DescriptionKind: descriptionKind(kind),
		Required: a.GetRequired(), Optional: a.GetOptional(), Computed: a.GetComputed(),
		Sensitive: a.GetSensitive(), Deprecated: a.GetDeprecated(), WriteOnly: a.GetWriteOnly(),
	}
	if len(a.GetType()) > 0 { // Attributes with nested ones have no type.
		if err := decodeType(a.GetType(), &out.AttributeType); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func wireParameter(p interface {
	GetName() string
	GetType() []byte
	GetAllowNullValue() bool
}) (*tfjson.FunctionParameter, error) {
	out := &tfjson.FunctionParameter{Name: p.GetName(), IsNullable: p.GetAllowNullValue()}
	return out, decodeType(p.GetType(), &out.Type)
}

func descriptionKind(kind fmt.Stringer) tfjson.SchemaDescriptionKind {
	if kind.String() == "MARKDOWN" {
		return tfjson.SchemaDescriptionKindMarkdown
	}
	return tfjson.SchemaDescriptionKindPlain
}

// nestingMode returns an empty mode, which does not compile, for unknown ones.
func nestingMode(mode fmt.Stringer) tfjson.SchemaNestingMode {
	switch m := tfjson.SchemaNestingMode(strings.ToLower(mode.String())); m {
	case tfjson.SchemaNestingModeSingle, tfjson.SchemaNestingModeGroup, tfjson.SchemaNestingModeList, tfjson.SchemaNestingModeSet, tfjson.SchemaNestingModeMap:
		return m
	}
	return ""
}

func schemas5(ctx context.Context, p tfplugin5.ProviderClient) (*providerSchema, error) {
	resp, err := p.GetSchema(ctx, &tfplugin5.GetProviderSchema_Request{})
	if err != nil {
		return nil, err
	}
	ids, err := p.GetResourceIdentitySchemas(ctx, &tfplugin5.GetResourceIdentitySchemas_Request{})
	if status.Code(err) == codes.Unimplemented { // Older providers do not have it.
		ids, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, d := range slices.Concat(resp.Diagnostics, ids.GetDiagnostics()) {
		if d.GetSeverity() == tfplugin5.Diagnostic_ERROR {
			return nil, errAttach
		}
	}
	out := &providerSchema{Functions: make(map[string]*tfjson.FunctionSignature, len(resp.Functions))}
	if resp.Provider != nil {
		if out.Provider.Block, err = block5(resp.Provider.Block); err != nil {
			return nil, err
		}
	}
	group := func(in map[string]*tfplugin5.Schema) map[string]tfjson.Schema {
		group := make(map[string]tfjson.Schema, len(in))
		for name, s := range in {
			b, blockErr := block5(s.GetBlock())
			err = cmp.Or(err, blockErr)
			group[name] = tfjson.Schema{Block: b}
		}
		return group
	}
	actions := make(map[string]*tfplugin5.Schema, len(resp.ActionSchemas))
	for name, a := range resp.ActionSchemas {
		actions[name] = a.GetSchema()
	}
	out.ResourceTypes, out.DataSources = group(resp.ResourceSchemas), group(resp.DataSourceSchemas)
	out.EphemeralResourceTypes, out.Actions = group(resp.EphemeralResourceSchemas), group(actions)
	if err != nil {
		return nil, err
	}
	for name, id := range ids.GetIdentitySchemas() {
		s, ok := out.ResourceTypes[name]
		if !ok || id == nil {
			continue
		}
		s.Identity = &tfjson.SchemaNestedAttributeType{NestingMode: tfjson.SchemaNestingModeSingle, Attributes: make(map[string]*tfjson.SchemaAttribute, len(id.IdentityAttributes))}
		for _, a := range id.IdentityAttributes {
			attr := &tfjson.SchemaAttribute{Description: a.GetDescription(), Required: a.GetRequiredForImport(), Optional: a.GetOptionalForImport()}
			if err := decodeType(a.GetType(), &attr.AttributeType); err != nil {
				return nil, err
			}
			s.Identity.Attributes[a.GetName()] = attr
		}
		out.ResourceTypes[name] = s
	}
	for name, fn := range resp.Functions {
		sig := &tfjson.FunctionSignature{}
		if err := decodeType(fn.GetReturn().GetType(), &sig.ReturnType); err != nil {
			return nil, err
		}
		for _, p := range fn.GetParameters() {
			param, err := wireParameter(p)
			if err != nil {
				return nil, err
			}
			sig.Parameters = append(sig.Parameters, param)
		}
		if p := fn.GetVariadicParameter(); p != nil {
			if sig.VariadicParameter, err = wireParameter(p); err != nil {
				return nil, err
			}
		}
		out.Functions[name] = sig
	}
	return out, nil
}

func block5(in *tfplugin5.Schema_Block) (*tfjson.SchemaBlock, error) {
	if in == nil {
		return nil, invalidSchema
	}
	out := &tfjson.SchemaBlock{
		Description: in.Description, DescriptionKind: descriptionKind(in.DescriptionKind), Deprecated: in.Deprecated,
		NestedBlocks: make(map[string]*tfjson.SchemaBlockType, len(in.BlockTypes)),
	}
	var err error
	if out.Attributes, err = attributes5(in.Attributes); err != nil {
		return nil, err
	}
	for _, b := range in.BlockTypes {
		nested, err := block5(b.GetBlock())
		if err != nil {
			return nil, err
		}
		out.NestedBlocks[b.TypeName] = &tfjson.SchemaBlockType{NestingMode: nestingMode(b.Nesting), Block: nested, MinItems: uint64(b.MinItems), MaxItems: uint64(b.MaxItems)}
	}
	return out, nil
}

func attributes5(in []*tfplugin5.Schema_Attribute) (map[string]*tfjson.SchemaAttribute, error) {
	out := make(map[string]*tfjson.SchemaAttribute, len(in))
	for _, a := range in {
		attr, err := wireAttribute(a, a.GetDescriptionKind())
		if err != nil {
			return nil, err
		}
		out[a.GetName()] = attr
	}
	return out, nil
}

func path5(in *tfplugin5.AttributePath) (*tftypes.AttributePath, error) {
	if in == nil {
		return nil, nil
	}
	steps := make([]tftypes.AttributePathStep, 0, len(in.Steps))
	for _, step := range in.Steps {
		switch s := step.GetSelector().(type) {
		case *tfplugin5.AttributePath_Step_AttributeName:
			steps = append(steps, tftypes.AttributeName(s.AttributeName))
		case *tfplugin5.AttributePath_Step_ElementKeyString:
			steps = append(steps, tftypes.ElementKeyString(s.ElementKeyString))
		case *tfplugin5.AttributePath_Step_ElementKeyInt:
			steps = append(steps, tftypes.ElementKeyInt(s.ElementKeyInt))
		default:
			return nil, errUnknownStep
		}
	}
	return tftypes.NewAttributePathWithSteps(steps), nil
}

func schemas6(ctx context.Context, p tfplugin6.ProviderClient) (*providerSchema, error) {
	resp, err := p.GetProviderSchema(ctx, &tfplugin6.GetProviderSchema_Request{})
	if err != nil {
		return nil, err
	}
	ids, err := p.GetResourceIdentitySchemas(ctx, &tfplugin6.GetResourceIdentitySchemas_Request{})
	if status.Code(err) == codes.Unimplemented { // Older providers do not have it.
		ids, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, d := range slices.Concat(resp.Diagnostics, ids.GetDiagnostics()) {
		if d.GetSeverity() == tfplugin6.Diagnostic_ERROR {
			return nil, errAttach
		}
	}
	out := &providerSchema{Functions: make(map[string]*tfjson.FunctionSignature, len(resp.Functions))}
	if resp.Provider != nil {
		if out.Provider.Block, err = block6(resp.Provider.Block); err != nil {
			return nil, err
		}
	}
	group := func(in map[string]*tfplugin6.Schema) map[string]tfjson.Schema {
		group := make(map[string]tfjson.Schema, len(in))
		for name, s := range in {
			b, blockErr := block6(s.GetBlock())
			err = cmp.Or(err, blockErr)
			group[name] = tfjson.Schema{Block: b}
		}
		return group
	}
	actions := make(map[string]*tfplugin6.Schema, len(resp.ActionSchemas))
	for name, a := range resp.ActionSchemas {
		actions[name] = a.GetSchema()
	}
	out.ResourceTypes, out.DataSources = group(resp.ResourceSchemas), group(resp.DataSourceSchemas)
	out.EphemeralResourceTypes, out.Actions = group(resp.EphemeralResourceSchemas), group(actions)
	if err != nil {
		return nil, err
	}
	for name, id := range ids.GetIdentitySchemas() {
		s, ok := out.ResourceTypes[name]
		if !ok || id == nil {
			continue
		}
		s.Identity = &tfjson.SchemaNestedAttributeType{NestingMode: tfjson.SchemaNestingModeSingle, Attributes: make(map[string]*tfjson.SchemaAttribute, len(id.IdentityAttributes))}
		for _, a := range id.IdentityAttributes {
			attr := &tfjson.SchemaAttribute{Description: a.GetDescription(), Required: a.GetRequiredForImport(), Optional: a.GetOptionalForImport()}
			if err := decodeType(a.GetType(), &attr.AttributeType); err != nil {
				return nil, err
			}
			s.Identity.Attributes[a.GetName()] = attr
		}
		out.ResourceTypes[name] = s
	}
	for name, fn := range resp.Functions {
		sig := &tfjson.FunctionSignature{}
		if err := decodeType(fn.GetReturn().GetType(), &sig.ReturnType); err != nil {
			return nil, err
		}
		for _, p := range fn.GetParameters() {
			param, err := wireParameter(p)
			if err != nil {
				return nil, err
			}
			sig.Parameters = append(sig.Parameters, param)
		}
		if p := fn.GetVariadicParameter(); p != nil {
			if sig.VariadicParameter, err = wireParameter(p); err != nil {
				return nil, err
			}
		}
		out.Functions[name] = sig
	}
	return out, nil
}

func block6(in *tfplugin6.Schema_Block) (*tfjson.SchemaBlock, error) {
	if in == nil {
		return nil, invalidSchema
	}
	out := &tfjson.SchemaBlock{
		Description: in.Description, DescriptionKind: descriptionKind(in.DescriptionKind), Deprecated: in.Deprecated,
		NestedBlocks: make(map[string]*tfjson.SchemaBlockType, len(in.BlockTypes)),
	}
	var err error
	if out.Attributes, err = attributes6(in.Attributes); err != nil {
		return nil, err
	}
	for _, b := range in.BlockTypes {
		nested, err := block6(b.GetBlock())
		if err != nil {
			return nil, err
		}
		out.NestedBlocks[b.TypeName] = &tfjson.SchemaBlockType{NestingMode: nestingMode(b.Nesting), Block: nested, MinItems: uint64(b.MinItems), MaxItems: uint64(b.MaxItems)}
	}
	return out, nil
}

func attributes6(in []*tfplugin6.Schema_Attribute) (map[string]*tfjson.SchemaAttribute, error) {
	out := make(map[string]*tfjson.SchemaAttribute, len(in))
	for _, a := range in {
		attr, err := wireAttribute(a, a.GetDescriptionKind())
		if err != nil {
			return nil, err
		}
		if nested := a.GetNestedType(); nested != nil {
			attr.AttributeNestedType = &tfjson.SchemaNestedAttributeType{NestingMode: nestingMode(nested.Nesting)}
			if attr.AttributeNestedType.Attributes, err = attributes6(nested.Attributes); err != nil {
				return nil, err
			}
		}
		out[a.GetName()] = attr
	}
	return out, nil
}

func path6(in *tfplugin6.AttributePath) (*tftypes.AttributePath, error) {
	if in == nil {
		return nil, nil
	}
	steps := make([]tftypes.AttributePathStep, 0, len(in.Steps))
	for _, step := range in.Steps {
		switch s := step.GetSelector().(type) {
		case *tfplugin6.AttributePath_Step_AttributeName:
			steps = append(steps, tftypes.AttributeName(s.AttributeName))
		case *tfplugin6.AttributePath_Step_ElementKeyString:
			steps = append(steps, tftypes.ElementKeyString(s.ElementKeyString))
		case *tfplugin6.AttributePath_Step_ElementKeyInt:
			steps = append(steps, tftypes.ElementKeyInt(s.ElementKeyInt))
		default:
			return nil, errUnknownStep
		}
	}
	return tftypes.NewAttributePathWithSteps(steps), nil
}
