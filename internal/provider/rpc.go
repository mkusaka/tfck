package provider

import (
	"context"
	"errors"
	"io"
	"maps"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/hashicorp/go-hclog"
	tfjson "github.com/hashicorp/terraform-json"
	v5 "github.com/hashicorp/terraform-plugin-go/tfprotov5"
	v6 "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/magodo/terraform-client-go/tfclient"
	"github.com/magodo/terraform-client-go/tfclient/tfprotov5/tf5client"
	"github.com/magodo/terraform-client-go/tfclient/tfprotov6/tf6client"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/msgpack"
)

type connection struct {
	raw    *tfclient.RawClient
	cancel context.CancelFunc
}

var errAttach = errors.New("provider startup or schema retrieval failed")

// Attach executes a caller-selected, trusted provider with ambient permissions.
// The supplied context controls the lifetime of the process. Attach and Close
// must not race with registry reads. Live schemas supersede offline snapshots.
func (r *Registry) Attach(ctx context.Context, binaryPath string) error {
	path, err := filepath.Abs(binaryPath)
	if err != nil || binaryPath == "" || ctx.Err() != nil {
		return errAttach
	}
	lifetime, cancel := context.WithCancel(ctx)
	// The upstream schema adapter uses context.Background internally.
	// Killing the subprocess bounds that initial exchange as well.
	deadline := time.AfterFunc(30*time.Second, cancel)
	defer deadline.Stop()
	raw, err := tfclient.NewRaw(tfclient.Option{
		Cmd:          exec.CommandContext(lifetime, path),
		Logger:       hclog.NewNullLogger(),
		StartTimeout: 10 * time.Second,
		Stderr:       io.Discard,
		SyncStdout:   io.Discard,
		SyncStderr:   io.Discard,
	})
	if err != nil {
		cancel()
		return errAttach
	}
	c := &connection{raw, cancel}
	types, err := c.discover()
	if err != nil || !deadline.Stop() || lifetime.Err() != nil {
		c.close()
		return errAttach
	}
	for name := range types {
		if existing := r.types[name]; existing != nil && existing.rpc != nil {
			c.close()
			return invalidSchema
		}
	}
	maps.Copy(r.types, types)
	r.clients = append(r.clients, c)
	return nil
}

func (c *connection) discover() (map[string]*block, error) {
	var schema *typ.GetProviderSchemaResponse
	if client := c.raw.AsV5Client(); client != nil {
		x, err := tf5client.New(nil, client, nil)
		if err != nil {
			return nil, errAttach
		}
		schema, _ = x.GetProviderSchema()
	} else {
		x, err := tf6client.New(nil, c.raw.AsV6Client(), nil)
		if err != nil {
			return nil, errAttach
		}
		schema, _ = x.GetProviderSchema()
	}
	types := make(map[string]*block, len(schema.ResourceTypes)+len(schema.DataSources))
	for prefix, group := range map[string]map[string]tfjson.Schema{"": schema.ResourceTypes, "data.": schema.DataSources} {
		for name, s := range group {
			b, err := compile(s.Block)
			if err != nil {
				return nil, err
			}
			b.rpc = c.validate
			types[prefix+name] = b
		}
	}
	return types, nil
}

func (c *connection) close() {
	c.cancel()
	c.raw.Kill()
}

func (r *Registry) Close() {
	if len(r.clients) == 0 {
		return
	}
	for _, c := range r.clients {
		c.close()
	}
	for _, b := range r.types {
		b.rpc = nil
	}
	r.clients = nil
}

func (c *connection) validate(ctx context.Context, resource string, config cty.Value, ty cty.Type) []Diagnostic {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return rpcFailure()
	}
	mp, err := msgpack.Marshal(config, ty)
	if err != nil {
		return rpcFailure()
	}
	name, data := strings.CutPrefix(resource, "data.")
	if p := c.raw.AsV5Client(); p != nil {
		return validate5(ctx, p, name, data, &v5.DynamicValue{MsgPack: mp})
	}
	return validate6(ctx, c.raw.AsV6Client(), name, data, &v6.DynamicValue{MsgPack: mp})
}

func rpcFailure() []Diagnostic {
	return []Diagnostic{{Code: "TFCK-V009", Severity: "deferred", Message: "Provider RPC validation did not complete."}}
}

func validate5(ctx context.Context, p tf5client.TFProtoV5Client, name string, data bool, config *v5.DynamicValue) []Diagnostic {
	var ds []*v5.Diagnostic
	if data {
		res, err := p.ValidateDataSourceConfig(ctx, &v5.ValidateDataSourceConfigRequest{TypeName: name, Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	} else {
		res, err := p.ValidateResourceTypeConfig(ctx, &v5.ValidateResourceTypeConfigRequest{TypeName: name, Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	}
	var out []Diagnostic
	for _, d := range ds {
		if d == nil || d.Severity != v5.DiagnosticSeverityWarning && d.Severity != v5.DiagnosticSeverityError {
			out = append(out, rpcFailure()...)
			continue
		}
		out = append(out, rpcDiagnostic(d.Severity == v5.DiagnosticSeverityWarning, d.Attribute))
	}
	return out
}

func validate6(ctx context.Context, p tf6client.TFProtoV6Client, name string, data bool, config *v6.DynamicValue) []Diagnostic {
	var ds []*v6.Diagnostic
	if data {
		res, err := p.ValidateDataResourceConfig(ctx, &v6.ValidateDataResourceConfigRequest{TypeName: name, Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	} else {
		res, err := p.ValidateResourceConfig(ctx, &v6.ValidateResourceConfigRequest{TypeName: name, Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	}
	var out []Diagnostic
	for _, d := range ds {
		if d == nil || d.Severity != v6.DiagnosticSeverityWarning && d.Severity != v6.DiagnosticSeverityError {
			out = append(out, rpcFailure()...)
			continue
		}
		out = append(out, rpcDiagnostic(d.Severity == v6.DiagnosticSeverityWarning, d.Attribute))
	}
	return out
}

// Retain the schema path. Raw summaries, detail text, set elements and map
// keys may all contain sensitive configuration values.
func rpcDiagnostic(warn bool, path *tftypes.AttributePath) Diagnostic {
	var names []string
	var topLevel bool
	if path != nil {
		steps := path.Steps()
		for _, step := range steps {
			switch s := step.(type) {
			case tftypes.AttributeName:
				names = append(names, string(s))
			case *tftypes.AttributeName:
				if s != nil {
					names = append(names, string(*s))
				}
			}
		}
		topLevel = len(steps) == 1 && len(names) == 1
	}
	attr := strings.Join(names, ".")
	if warn {
		return Diagnostic{Code: "TFCK-V010", Severity: "warning", Attribute: attr, Message: "Provider returned a configuration warning."}
	}
	return Diagnostic{Code: "TFCK-V010", Severity: "error", Attribute: attr, Message: "Provider rejected this configuration.", topLevel: topLevel}
}
