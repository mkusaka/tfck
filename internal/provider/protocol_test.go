package provider

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	v5 "github.com/hashicorp/terraform-plugin-go/tfprotov5"
	v6 "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/magodo/terraform-client-go/tfclient/tfprotov5/tf5client"
	"github.com/magodo/terraform-client-go/tfclient/tfprotov6/tf6client"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/msgpack"
)

type mock5 struct{ tf5client.TFProtoV5Client }
type mock6 struct{ tf6client.TFProtoV6Client }

// Decode using the server's type system, independently of cty.
func checkPayload(name string, config interface {
	Unmarshal(tftypes.Type) (tftypes.Value, error)
}) error {
	if name != "example" {
		return errors.New("wrong resource")
	}
	v, err := config.Unmarshal(tftypes.Object{AttributeTypes: map[string]tftypes.Type{"key": tftypes.String, "output": tftypes.Bool}})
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

func (mock5) ValidateResourceTypeConfig(_ context.Context, req *v5.ValidateResourceTypeConfigRequest) (*v5.ValidateResourceTypeConfigResponse, error) {
	if req.ClientCapabilities == nil || !req.ClientCapabilities.WriteOnlyAttributesAllowed {
		return nil, errors.New("missing write-only attribute capability")
	}
	return &v5.ValidateResourceTypeConfigResponse{Diagnostics: []*v5.Diagnostic{{Severity: v5.DiagnosticSeverityError, Summary: "Invalid input", Detail: "Use a different key.", Attribute: tftypes.NewAttributePath().WithAttributeName("key")}}}, checkPayload(req.TypeName, req.Config)
}
func (mock6) ValidateResourceConfig(_ context.Context, req *v6.ValidateResourceConfigRequest) (*v6.ValidateResourceConfigResponse, error) {
	if req.ClientCapabilities == nil || !req.ClientCapabilities.WriteOnlyAttributesAllowed {
		return nil, errors.New("missing write-only attribute capability")
	}
	return &v6.ValidateResourceConfigResponse{Diagnostics: []*v6.Diagnostic{{Severity: v6.DiagnosticSeverityWarning, Summary: "Check input", Detail: "Review this key.", Attribute: tftypes.NewAttributePath().WithAttributeName("key")}}}, checkPayload(req.TypeName, req.Config)
}
func (mock5) ValidateDataSourceConfig(_ context.Context, req *v5.ValidateDataSourceConfigRequest) (*v5.ValidateDataSourceConfigResponse, error) {
	return &v5.ValidateDataSourceConfigResponse{}, checkPayload(req.TypeName, req.Config)
}
func (mock6) ValidateDataResourceConfig(_ context.Context, req *v6.ValidateDataResourceConfigRequest) (*v6.ValidateDataResourceConfigResponse, error) {
	return &v6.ValidateDataResourceConfigResponse{}, checkPayload(req.TypeName, req.Config)
}

func (mock5) ValidateEphemeralResourceConfig(_ context.Context, req *v5.ValidateEphemeralResourceConfigRequest) (*v5.ValidateEphemeralResourceConfigResponse, error) {
	return &v5.ValidateEphemeralResourceConfigResponse{}, checkPayload(req.TypeName, req.Config)
}
func (mock6) ValidateEphemeralResourceConfig(_ context.Context, req *v6.ValidateEphemeralResourceConfigRequest) (*v6.ValidateEphemeralResourceConfigResponse, error) {
	return &v6.ValidateEphemeralResourceConfigResponse{}, checkPayload(req.TypeName, req.Config)
}

func (mock5) PrepareProviderConfig(_ context.Context, req *v5.PrepareProviderConfigRequest) (*v5.PrepareProviderConfigResponse, error) {
	return &v5.PrepareProviderConfigResponse{Diagnostics: []*v5.Diagnostic{{Severity: v5.DiagnosticSeverityError, Summary: "Invalid configuration", Attribute: tftypes.NewAttributePath().WithAttributeName("key")}}}, checkPayload("example", req.Config)
}

func (mock6) ValidateProviderConfig(_ context.Context, req *v6.ValidateProviderConfigRequest) (*v6.ValidateProviderConfigResponse, error) {
	return &v6.ValidateProviderConfigResponse{Diagnostics: []*v6.Diagnostic{{Severity: v6.DiagnosticSeverityError, Summary: "Invalid configuration", Attribute: tftypes.NewAttributePath().WithAttributeName("key")}}}, checkPayload("example", req.Config)
}

func TestProtocolAdapters(t *testing.T) {
	obj := cty.ObjectVal(map[string]cty.Value{"key": cty.UnknownVal(cty.String), "output": cty.NullVal(cty.Bool)})
	payload, err := msgpack.Marshal(obj, obj.Type())
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []bool{false, true} {
		a := validate5(t.Context(), mock5{}, "example", data, &v5.DynamicValue{MsgPack: payload}, obj)
		b := validate6(t.Context(), mock6{}, "example", data, &v6.DynamicValue{MsgPack: payload}, obj)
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
	a := validate5(t.Context(), mock5{}, "ephemeral.example", false, &v5.DynamicValue{MsgPack: payload}, obj)
	b := validate6(t.Context(), mock6{}, "ephemeral.example", false, &v6.DynamicValue{MsgPack: payload}, obj)
	if len(a)+len(b) != 0 {
		t.Fatalf("ephemeral resource errors: %v %v", a, b)
	}
	for _, got := range [][]Diagnostic{
		validate5(t.Context(), mock5{}, configName, false, &v5.DynamicValue{MsgPack: payload}, obj),
		validate6(t.Context(), mock6{}, configName, false, &v6.DynamicValue{MsgPack: payload}, cty.NilVal),
	} {
		if len(got) != 1 || got[0].Code != "TFCK-V010" || got[0].Attribute != "key" || got[0].Actual != "" {
			t.Fatal(got)
		}
	}
	if got := validate5(t.Context(), mock5{}, "wrong", false, &v5.DynamicValue{}, cty.NilVal); len(got) != 1 || got[0].Severity != "deferred" {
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
		a := validate5(ctx, mock5{}, "example", data, &v5.DynamicValue{MsgPack: payload}, obj)
		b := validate6(ctx, mock6{}, "example", data, &v6.DynamicValue{MsgPack: payload}, obj)
		if !slices.Equal(a, rpcFailure()) || !slices.Equal(b, rpcFailure()) {
			t.Fatal("accepted a late validation reply")
		}
	}
}

// answer5 and answer6 give the same reply to every kind of validation.
type answer5 struct {
	mock5
	diagnostics []*v5.Diagnostic
	err         error
	empty       bool
	calls       *[]string
}

type answer6 struct {
	mock6
	diagnostics []*v6.Diagnostic
	err         error
	empty       bool
	calls       *[]string
}

func reply[T any](calls *[]string, call string, empty bool, err error, v T) (*T, error) {
	*calls = append(*calls, call)
	if empty {
		return nil, err
	}
	return &v, err
}

func (a answer5) PrepareProviderConfig(context.Context, *v5.PrepareProviderConfigRequest) (*v5.PrepareProviderConfigResponse, error) {
	return reply(a.calls, "config", a.empty, a.err, v5.PrepareProviderConfigResponse{Diagnostics: a.diagnostics})
}

func (a answer5) ValidateDataSourceConfig(_ context.Context, r *v5.ValidateDataSourceConfigRequest) (*v5.ValidateDataSourceConfigResponse, error) {
	return reply(a.calls, "data "+r.TypeName, a.empty, a.err, v5.ValidateDataSourceConfigResponse{Diagnostics: a.diagnostics})
}

func (a answer5) ValidateEphemeralResourceConfig(_ context.Context, r *v5.ValidateEphemeralResourceConfigRequest) (*v5.ValidateEphemeralResourceConfigResponse, error) {
	return reply(a.calls, "ephemeral "+r.TypeName, a.empty, a.err, v5.ValidateEphemeralResourceConfigResponse{Diagnostics: a.diagnostics})
}

func (a answer5) ValidateResourceTypeConfig(_ context.Context, r *v5.ValidateResourceTypeConfigRequest) (*v5.ValidateResourceTypeConfigResponse, error) {
	return reply(a.calls, "resource "+r.TypeName, a.empty, a.err, v5.ValidateResourceTypeConfigResponse{Diagnostics: a.diagnostics})
}

func (a answer6) ValidateProviderConfig(context.Context, *v6.ValidateProviderConfigRequest) (*v6.ValidateProviderConfigResponse, error) {
	return reply(a.calls, "config", a.empty, a.err, v6.ValidateProviderConfigResponse{Diagnostics: a.diagnostics})
}

func (a answer6) ValidateDataResourceConfig(_ context.Context, r *v6.ValidateDataResourceConfigRequest) (*v6.ValidateDataResourceConfigResponse, error) {
	return reply(a.calls, "data "+r.TypeName, a.empty, a.err, v6.ValidateDataResourceConfigResponse{Diagnostics: a.diagnostics})
}

func (a answer6) ValidateEphemeralResourceConfig(_ context.Context, r *v6.ValidateEphemeralResourceConfigRequest) (*v6.ValidateEphemeralResourceConfigResponse, error) {
	return reply(a.calls, "ephemeral "+r.TypeName, a.empty, a.err, v6.ValidateEphemeralResourceConfigResponse{Diagnostics: a.diagnostics})
}

func (a answer6) ValidateResourceConfig(_ context.Context, r *v6.ValidateResourceConfigRequest) (*v6.ValidateResourceConfigResponse, error) {
	return reply(a.calls, "resource "+r.TypeName, a.empty, a.err, v6.ValidateResourceConfigResponse{Diagnostics: a.diagnostics})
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
				a.diagnostics = []*v5.Diagnostic{{Severity: v5.DiagnosticSeverityWarning}, {Severity: v5.DiagnosticSeverityError}, {}, nil}
				b.diagnostics = []*v6.Diagnostic{{Severity: v6.DiagnosticSeverityWarning}, {Severity: v6.DiagnosticSeverityError}, {}, nil}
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
