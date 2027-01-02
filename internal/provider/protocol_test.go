package provider

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	v6 "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/mkusaka/tfck/internal/provider/tfplugin5"
	"github.com/mkusaka/tfck/internal/provider/tfplugin6"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/msgpack"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type mock5 struct{ tfplugin5.ProviderClient }
type mock6 struct{ tfplugin6.ProviderClient }

var (
	key5 = &tfplugin5.AttributePath{Steps: []*tfplugin5.AttributePath_Step{{Selector: &tfplugin5.AttributePath_Step_AttributeName{AttributeName: "key"}}}}
	key6 = &tfplugin6.AttributePath{Steps: []*tfplugin6.AttributePath_Step{{Selector: &tfplugin6.AttributePath_Step_AttributeName{AttributeName: "key"}}}}
)

// Decode using the server's type system, independently of cty.
func checkPayload(name string, config interface{ GetMsgpack() []byte }) error {
	if name != "example" {
		return errors.New("wrong resource")
	}
	v, err := (&v6.DynamicValue{MsgPack: config.GetMsgpack()}).Unmarshal(tftypes.Object{AttributeTypes: map[string]tftypes.Type{"key": tftypes.String, "output": tftypes.Bool}})
	if err != nil {
		return err
	}
	var attrs map[string]tftypes.Value
	if err := v.As(&attrs); err != nil {
		return err
	}
	if attrs["key"].IsKnown() || !attrs["output"].IsNull() {
		return errors.New("lost unknown or null")
	}
	return nil
}

func (mock5) ValidateResourceTypeConfig(_ context.Context, req *tfplugin5.ValidateResourceTypeConfig_Request, _ ...grpc.CallOption) (*tfplugin5.ValidateResourceTypeConfig_Response, error) {
	if req.ClientCapabilities == nil || !req.ClientCapabilities.WriteOnlyAttributesAllowed {
		return nil, errors.New("missing write-only attribute capability")
	}
	return &tfplugin5.ValidateResourceTypeConfig_Response{Diagnostics: []*tfplugin5.Diagnostic{{Severity: tfplugin5.Diagnostic_ERROR, Summary: "Invalid input", Detail: "Use a different key.", Attribute: key5}}}, checkPayload(req.TypeName, req.Config)
}
func (mock6) ValidateResourceConfig(_ context.Context, req *tfplugin6.ValidateResourceConfig_Request, _ ...grpc.CallOption) (*tfplugin6.ValidateResourceConfig_Response, error) {
	if req.ClientCapabilities == nil || !req.ClientCapabilities.WriteOnlyAttributesAllowed {
		return nil, errors.New("missing write-only attribute capability")
	}
	return &tfplugin6.ValidateResourceConfig_Response{Diagnostics: []*tfplugin6.Diagnostic{{Severity: tfplugin6.Diagnostic_WARNING, Summary: "Check input", Detail: "Review this key.", Attribute: key6}}}, checkPayload(req.TypeName, req.Config)
}
func (mock5) ValidateDataSourceConfig(_ context.Context, req *tfplugin5.ValidateDataSourceConfig_Request, _ ...grpc.CallOption) (*tfplugin5.ValidateDataSourceConfig_Response, error) {
	return &tfplugin5.ValidateDataSourceConfig_Response{}, checkPayload(req.TypeName, req.Config)
}
func (mock6) ValidateDataResourceConfig(_ context.Context, req *tfplugin6.ValidateDataResourceConfig_Request, _ ...grpc.CallOption) (*tfplugin6.ValidateDataResourceConfig_Response, error) {
	return &tfplugin6.ValidateDataResourceConfig_Response{}, checkPayload(req.TypeName, req.Config)
}

func (mock5) ValidateEphemeralResourceConfig(_ context.Context, req *tfplugin5.ValidateEphemeralResourceConfig_Request, _ ...grpc.CallOption) (*tfplugin5.ValidateEphemeralResourceConfig_Response, error) {
	return &tfplugin5.ValidateEphemeralResourceConfig_Response{}, checkPayload(req.TypeName, req.Config)
}
func (mock6) ValidateEphemeralResourceConfig(_ context.Context, req *tfplugin6.ValidateEphemeralResourceConfig_Request, _ ...grpc.CallOption) (*tfplugin6.ValidateEphemeralResourceConfig_Response, error) {
	return &tfplugin6.ValidateEphemeralResourceConfig_Response{}, checkPayload(req.TypeName, req.Config)
}

func (mock5) PrepareProviderConfig(_ context.Context, req *tfplugin5.PrepareProviderConfig_Request, _ ...grpc.CallOption) (*tfplugin5.PrepareProviderConfig_Response, error) {
	return &tfplugin5.PrepareProviderConfig_Response{Diagnostics: []*tfplugin5.Diagnostic{{Severity: tfplugin5.Diagnostic_ERROR, Summary: "Invalid configuration", Attribute: key5}}}, checkPayload("example", req.Config)
}

func (mock6) ValidateProviderConfig(_ context.Context, req *tfplugin6.ValidateProviderConfig_Request, _ ...grpc.CallOption) (*tfplugin6.ValidateProviderConfig_Response, error) {
	return &tfplugin6.ValidateProviderConfig_Response{Diagnostics: []*tfplugin6.Diagnostic{{Severity: tfplugin6.Diagnostic_ERROR, Summary: "Invalid configuration", Attribute: key6}}}, checkPayload("example", req.Config)
}

func TestProtocolAdapters(t *testing.T) {
	obj := cty.ObjectVal(map[string]cty.Value{"key": cty.UnknownVal(cty.String), "output": cty.NullVal(cty.Bool)})
	payload, err := msgpack.Marshal(obj, obj.Type())
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []bool{false, true} {
		a := validate5(t.Context(), mock5{}, "example", data, &tfplugin5.DynamicValue{Msgpack: payload}, obj)
		b := validate6(t.Context(), mock6{}, "example", data, &tfplugin6.DynamicValue{Msgpack: payload}, obj)
		if data {
			if len(a)+len(b) != 0 {
				t.Fatalf("data source errors: %v %v", a, b)
			}
		} else if len(a) != 1 || len(b) != 1 || a[0].Severity != "error" || b[0].Severity != "warning" || a[0].Attribute != "key" || b[0].Attribute != "key" {
			t.Fatalf("unexpected diagnostics: %v %v", a, b)
		} else if a[0].ProviderMessage != "Invalid input Use a different key." || b[0].ProviderMessage != "Check input Review this key." || a[0].Actual != "" || b[0].Actual != "" {
			t.Fatalf("unexpected details: %v %v", a, b)
		}
	}
	a := validate5(t.Context(), mock5{}, "ephemeral.example", false, &tfplugin5.DynamicValue{Msgpack: payload}, obj)
	b := validate6(t.Context(), mock6{}, "ephemeral.example", false, &tfplugin6.DynamicValue{Msgpack: payload}, obj)
	if len(a)+len(b) != 0 {
		t.Fatalf("ephemeral resource errors: %v %v", a, b)
	}
	for _, got := range [][]Diagnostic{
		validate5(t.Context(), mock5{}, configName, false, &tfplugin5.DynamicValue{Msgpack: payload}, obj),
		validate6(t.Context(), mock6{}, configName, false, &tfplugin6.DynamicValue{Msgpack: payload}, cty.NilVal),
	} {
		if len(got) != 1 || got[0].Code != "TFCK-V010" || got[0].Attribute != "key" || got[0].Actual != "" {
			t.Fatal(got)
		}
	}
	if got := validate5(t.Context(), mock5{}, "wrong", false, &tfplugin5.DynamicValue{}, cty.NilVal); len(got) != 1 || got[0].Severity != "deferred" {
		t.Fatal(got)
	}
}

func TestExpiredProviderRPC(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	obj := cty.ObjectVal(map[string]cty.Value{"key": cty.UnknownVal(cty.String), "output": cty.NullVal(cty.Bool)})
	payload, err := msgpack.Marshal(obj, obj.Type())
	if err != nil {
		t.Fatal(err)
	}
	// Expiry before dispatch must never dereference the transport.
	if got := new(connection).validate(ctx, "example", obj, obj.Type(), false); !slices.Equal(got, rpcFailure()) {
		t.Fatal("expired validation did not defer")
	}
	// The mock still returns a successful response after the caller deadline.
	for _, data := range []bool{true, false} {
		a := validate5(ctx, mock5{}, "example", data, &tfplugin5.DynamicValue{Msgpack: payload}, obj)
		b := validate6(ctx, mock6{}, "example", data, &tfplugin6.DynamicValue{Msgpack: payload}, obj)
		if !slices.Equal(a, rpcFailure()) || !slices.Equal(b, rpcFailure()) {
			t.Fatal("accepted a late validation reply")
		}
	}
}

// answer5 and answer6 give the same reply to every kind of validation.
type answer5 struct {
	mock5
	diagnostics []*tfplugin5.Diagnostic
	err         error
	empty       bool
	calls       *[]string
}

type answer6 struct {
	mock6
	diagnostics []*tfplugin6.Diagnostic
	err         error
	empty       bool
	calls       *[]string
}

func reply[T any](calls *[]string, call string, empty bool, err error, v *T) (*T, error) {
	*calls = append(*calls, call)
	if empty {
		return nil, err
	}
	return v, err
}

func (a answer5) PrepareProviderConfig(_ context.Context, _ *tfplugin5.PrepareProviderConfig_Request, _ ...grpc.CallOption) (*tfplugin5.PrepareProviderConfig_Response, error) {
	return reply(a.calls, "config", a.empty, a.err, &tfplugin5.PrepareProviderConfig_Response{Diagnostics: a.diagnostics})
}

func (a answer5) ValidateDataSourceConfig(_ context.Context, r *tfplugin5.ValidateDataSourceConfig_Request, _ ...grpc.CallOption) (*tfplugin5.ValidateDataSourceConfig_Response, error) {
	return reply(a.calls, "data "+r.TypeName, a.empty, a.err, &tfplugin5.ValidateDataSourceConfig_Response{Diagnostics: a.diagnostics})
}

func (a answer5) ValidateEphemeralResourceConfig(_ context.Context, r *tfplugin5.ValidateEphemeralResourceConfig_Request, _ ...grpc.CallOption) (*tfplugin5.ValidateEphemeralResourceConfig_Response, error) {
	return reply(a.calls, "ephemeral "+r.TypeName, a.empty, a.err, &tfplugin5.ValidateEphemeralResourceConfig_Response{Diagnostics: a.diagnostics})
}

func (a answer5) ValidateResourceTypeConfig(_ context.Context, r *tfplugin5.ValidateResourceTypeConfig_Request, _ ...grpc.CallOption) (*tfplugin5.ValidateResourceTypeConfig_Response, error) {
	return reply(a.calls, "resource "+r.TypeName, a.empty, a.err, &tfplugin5.ValidateResourceTypeConfig_Response{Diagnostics: a.diagnostics})
}

func (a answer6) ValidateProviderConfig(_ context.Context, _ *tfplugin6.ValidateProviderConfig_Request, _ ...grpc.CallOption) (*tfplugin6.ValidateProviderConfig_Response, error) {
	return reply(a.calls, "config", a.empty, a.err, &tfplugin6.ValidateProviderConfig_Response{Diagnostics: a.diagnostics})
}

func (a answer6) ValidateDataResourceConfig(_ context.Context, r *tfplugin6.ValidateDataResourceConfig_Request, _ ...grpc.CallOption) (*tfplugin6.ValidateDataResourceConfig_Response, error) {
	return reply(a.calls, "data "+r.TypeName, a.empty, a.err, &tfplugin6.ValidateDataResourceConfig_Response{Diagnostics: a.diagnostics})
}

func (a answer6) ValidateEphemeralResourceConfig(_ context.Context, r *tfplugin6.ValidateEphemeralResourceConfig_Request, _ ...grpc.CallOption) (*tfplugin6.ValidateEphemeralResourceConfig_Response, error) {
	return reply(a.calls, "ephemeral "+r.TypeName, a.empty, a.err, &tfplugin6.ValidateEphemeralResourceConfig_Response{Diagnostics: a.diagnostics})
}

func (a answer6) ValidateResourceConfig(_ context.Context, r *tfplugin6.ValidateResourceConfig_Request, _ ...grpc.CallOption) (*tfplugin6.ValidateResourceConfig_Response, error) {
	return reply(a.calls, "resource "+r.TypeName, a.empty, a.err, &tfplugin6.ValidateResourceConfig_Response{Diagnostics: a.diagnostics})
}

func TestProtocolReplies(t *testing.T) {
	canceled, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	for _, tc := range []struct {
		name, call string
		data       bool
	}{
		{configName, "config", false}, {"x", "data x", true}, {"ephemeral.x", "ephemeral x", false}, {"x", "resource x", false},
	} {
		// An unusable reply defers the check instead of passing it.
		for _, reply := range []struct {
			empty   bool
			err     error
			ctx     context.Context
			entries int
			want    []string
		}{
			{false, nil, t.Context(), 0, nil},
			{true, nil, t.Context(), 0, []string{"deferred"}},
			{false, errors.New("private"), t.Context(), 0, []string{"deferred"}},
			{false, nil, canceled, 0, []string{"deferred"}},
			{false, nil, t.Context(), 1, []string{"warning", "error", "deferred", "deferred"}},
		} {
			var calls []string
			a := answer5{err: reply.err, empty: reply.empty, calls: &calls}
			b := answer6{err: reply.err, empty: reply.empty, calls: &calls}
			if reply.entries > 0 {
				a.diagnostics = []*tfplugin5.Diagnostic{{Severity: tfplugin5.Diagnostic_WARNING}, {Severity: tfplugin5.Diagnostic_ERROR}, {}, nil}
				b.diagnostics = []*tfplugin6.Diagnostic{{Severity: tfplugin6.Diagnostic_WARNING}, {Severity: tfplugin6.Diagnostic_ERROR}, {}, nil}
			}
			for _, got := range [][]Diagnostic{validate5(reply.ctx, a, tc.name, tc.data, nil, cty.NilVal), validate6(reply.ctx, b, tc.name, tc.data, nil, cty.NilVal)} {
				var severities []string
				for _, d := range got {
					severities = append(severities, d.Severity)
				}
				if !slices.Equal(severities, reply.want) {
					t.Error(tc.call, severities, reply.want)
				}
			}
			if !slices.Equal(calls, []string{tc.call, tc.call}) {
				t.Error(calls, tc.call)
			}
		}
	}
}

type schemas5Client struct{ tfplugin5.ProviderClient }
type schemas6Client struct{ tfplugin6.ProviderClient }

func (schemas5Client) GetSchema(context.Context, *tfplugin5.GetProviderSchema_Request, ...grpc.CallOption) (*tfplugin5.GetProviderSchema_Response, error) {
	return &tfplugin5.GetProviderSchema_Response{ResourceSchemas: map[string]*tfplugin5.Schema{"x": {Block: &tfplugin5.Schema_Block{
		Attributes: []*tfplugin5.Schema_Attribute{{Name: "secret", Type: []byte(`"string"`), Optional: true, WriteOnly: true, DescriptionKind: tfplugin5.StringKind_MARKDOWN}},
		BlockTypes: []*tfplugin5.Schema_NestedBlock{{TypeName: "rule", Nesting: tfplugin5.Schema_NestedBlock_SET, MaxItems: 2, Block: &tfplugin5.Schema_Block{}}},
	}}}}, nil
}

func (schemas5Client) GetResourceIdentitySchemas(context.Context, *tfplugin5.GetResourceIdentitySchemas_Request, ...grpc.CallOption) (*tfplugin5.GetResourceIdentitySchemas_Response, error) {
	return nil, status.Error(codes.Unimplemented, "old provider")
}

func (schemas6Client) GetProviderSchema(context.Context, *tfplugin6.GetProviderSchema_Request, ...grpc.CallOption) (*tfplugin6.GetProviderSchema_Response, error) {
	return &tfplugin6.GetProviderSchema_Response{ResourceSchemas: map[string]*tfplugin6.Schema{"x": {Block: &tfplugin6.Schema_Block{
		Attributes: []*tfplugin6.Schema_Attribute{{Name: "rules", Optional: true, NestedType: &tfplugin6.Schema_Object{
			Nesting:    tfplugin6.Schema_Object_MAP,
			Attributes: []*tfplugin6.Schema_Attribute{{Name: "secret", Type: []byte(`"string"`), Optional: true, WriteOnly: true}},
		}}},
	}}}}, nil
}

func (schemas6Client) GetResourceIdentitySchemas(context.Context, *tfplugin6.GetResourceIdentitySchemas_Request, ...grpc.CallOption) (*tfplugin6.GetResourceIdentitySchemas_Response, error) {
	return &tfplugin6.GetResourceIdentitySchemas_Response{IdentitySchemas: map[string]*tfplugin6.ResourceIdentitySchema{"x": {
		IdentityAttributes: []*tfplugin6.ResourceIdentitySchema_IdentityAttribute{{Name: "id", Type: []byte(`"string"`), RequiredForImport: true}},
	}}}, nil
}

func TestProtocolSchemas(t *testing.T) {
	old, err := schemas5(t.Context(), schemas5Client{})
	if err != nil {
		t.Fatal(err)
	}
	block := old.ResourceTypes["x"].Block
	if a := block.Attributes["secret"]; !a.WriteOnly || a.AttributeType != cty.String || a.DescriptionKind != "markdown" {
		t.Errorf("%+v", a)
	}
	if b := block.NestedBlocks["rule"]; b.NestingMode != "set" || b.MaxItems != 2 {
		t.Errorf("%+v", b)
	}
	current, err := schemas6(t.Context(), schemas6Client{})
	if err != nil {
		t.Fatal(err)
	}
	x := current.ResourceTypes["x"]
	nested := x.Block.Attributes["rules"].AttributeNestedType
	if nested.NestingMode != "map" || !nested.Attributes["secret"].WriteOnly || !x.Identity.Attributes["id"].Required {
		t.Errorf("%+v, %+v", nested, x.Identity)
	}
}
