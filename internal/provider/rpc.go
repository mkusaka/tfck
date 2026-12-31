package provider

import (
	"context"
	"errors"
	"io"
	"maps"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	tfjson "github.com/hashicorp/terraform-json"
	v5 "github.com/hashicorp/terraform-plugin-go/tfprotov5"
	v6 "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/magodo/terraform-client-go/tfclient"
	"github.com/magodo/terraform-client-go/tfclient/tfprotov5/tf5client"
	"github.com/magodo/terraform-client-go/tfclient/tfprotov6/tf6client"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/msgpack"
)

type connection struct {
	raw    *tfclient.RawClient
	cancel context.CancelFunc
}

var errAttach = errors.New("provider startup or schema retrieval failed")

var ErrDuplicateProvider = errors.New("duplicate provider executable identity")

type providerBinary struct{ path, address, typ string }

// Attach starts trusted providers concurrently with ambient permissions. It
// retains successful connections and reports the first failure, if any.
// Attach and Close must not race with registry reads. Live schemas supersede
// offline snapshots and the context controls the lifetime of all processes.
func (r *Registry) Attach(ctx context.Context, binaries ...string) error {
	providers := make([]providerBinary, 0, len(binaries))
	for _, path := range binaries {
		p := providerBinary{path: path}
		if source, file, ok := strings.Cut(path, "="); ok {
			if address := SourceAddress(source); address != "" {
				p.path, p.address = file, address
			}
		}
		if p.address == "" {
			base := filepath.Base(p.path)
			if strings.EqualFold(filepath.Ext(base), ".exe") {
				base = base[:len(base)-4]
			}
			if name, ok := strings.CutPrefix(base, "terraform-provider-"); ok {
				name, _, _ = strings.Cut(name, "_")
				if ImpliedSource(name) != "" {
					p.typ = strings.ToLower(name)
				}
			}
		}
		providers = append(providers, p)
	}
	for _, err := range r.attach(ctx, providers) {
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Registry) attach(ctx context.Context, binaries []providerBinary) []error {
	results := make([]struct {
		client *connection
		types  map[string]*block
	}, len(binaries))
	errs := make([]error, len(binaries))
	var wg sync.WaitGroup
	for i, binary := range binaries {
		wg.Go(func() {
			results[i].client, results[i].types, errs[i] = startProvider(ctx, binary.path)
		})
	}
	wg.Wait()
	for i, result := range results {
		if result.client == nil {
			continue
		}
		binary := binaries[i]
		identity := binary.address
		if identity == "" {
			identity = binary.typ
		}
		switch {
		case r.attached[binary.address]:
			errs[i] = ErrDuplicateProvider
		case binary.address != "":
			for name, b := range result.types {
				r.types[ResourceKey(binary.address, name)] = b
			}
		case binary.typ != "":
			if r.plain == nil {
				r.plain = make(map[string][]map[string]*block)
			}
			if !r.attached[identity] {
				delete(r.plain, binary.typ)
			}
			r.plain[binary.typ] = append(r.plain[binary.typ], result.types)
		default:
			delete(result.types, configName) // An unidentifiable executable cannot supply an addressed configuration.
			for name := range result.types {
				if b := r.types[name]; b != nil && b.rpc != nil {
					errs[i] = invalidSchema
					break
				}
			}
			if errs[i] == nil {
				maps.Copy(r.types, result.types)
			}
		}
		if errs[i] != nil {
			result.client.close()
			continue
		}
		if identity != "" {
			if r.attached == nil {
				r.attached = make(map[string]bool)
			}
			r.attached[identity] = true
		}
		r.clients = append(r.clients, result.client)
	}
	return errs
}

func startProvider(ctx context.Context, binaryPath string) (c *connection, types map[string]*block, err error) {
	path, err := filepath.Abs(binaryPath)
	if err != nil || binaryPath == "" || ctx.Err() != nil {
		return nil, nil, errAttach
	}
	lifetime, cancel := context.WithCancel(ctx)
	var raw *tfclient.RawClient
	defer func() {
		if recover() != nil {
			c, types, err = nil, nil, errAttach
		}
		if c == nil {
			cancel()
			if raw != nil {
				raw.Kill()
			}
		}
	}()
	// The upstream schema adapter uses context.Background internally.
	// Killing the subprocess bounds that initial exchange as well.
	deadline := time.AfterFunc(30*time.Second, cancel)
	defer deadline.Stop()
	raw, err = tfclient.NewRaw(tfclient.Option{
		Cmd:          exec.CommandContext(lifetime, path),
		Logger:       hclog.NewNullLogger(),
		StartTimeout: 10 * time.Second,
		Stderr:       io.Discard,
		SyncStdout:   io.Discard,
		SyncStderr:   io.Discard,
	})
	if err != nil {
		return nil, nil, errAttach
	}
	c = &connection{raw, cancel}
	types, err = c.discover()
	if err != nil || !deadline.Stop() || lifetime.Err() != nil {
		return nil, nil, errAttach
	}
	return c, types, nil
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
	types := make(map[string]*block, 1+len(schema.ResourceTypes)+len(schema.DataSources)+len(schema.EphemeralResourceTypes))
	config := &block{}
	if schema.Provider.Block != nil {
		var err error
		config, err = compile(schema.Provider.Block)
		if err != nil {
			return nil, err
		}
		config.rpc = c.validate
	}
	config.functions = make(map[string]function.Function, len(schema.Functions))
	param := func(p typ.FunctionParam) function.Parameter {
		return function.Parameter{Name: p.Name, Type: p.Type, AllowNull: p.AllowNullValue}
	}
	for name, fn := range schema.Functions {
		var params []function.Parameter
		for _, p := range fn.Parameters {
			params = append(params, param(p))
		}
		var variadic *function.Parameter
		if fn.VariadicParameter != nil {
			v := param(*fn.VariadicParameter)
			variadic = &v
		}
		config.functions[name] = signature(fn.ReturnType, params, variadic)
	}
	types[configName] = config
	for prefix, group := range map[string]map[string]tfjson.Schema{"": schema.ResourceTypes, "data.": schema.DataSources, "ephemeral.": schema.EphemeralResourceTypes} {
		for name, s := range group {
			b, err := compile(s.Block)
			if err != nil {
				return nil, err
			}
			b.rpc = c.validate
			if s.Identity != nil {
				fields := make(map[string]cty.Type, len(s.Identity.Attributes))
				var optional []string
				for name, attr := range s.Identity.Attributes {
					fields[name] = attr.AttributeType
					if !attr.Required {
						optional = append(optional, name)
					}
				}
				b.identity = cty.ObjectWithOptionalAttrs(fields, optional)
			}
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
	for _, group := range r.plain {
		for _, schemas := range group {
			for _, b := range schemas {
				b.rpc = nil
			}
		}
	}
	r.clients, r.attached = nil, nil
}

func (c *connection) validate(ctx context.Context, resource string, config cty.Value, ty cty.Type, showDetails bool) []Diagnostic {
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
	if !showDetails {
		config = cty.NilVal
	}
	if p := c.raw.AsV5Client(); p != nil {
		return validate5(ctx, p, name, data, &v5.DynamicValue{MsgPack: mp}, config)
	}
	return validate6(ctx, c.raw.AsV6Client(), name, data, &v6.DynamicValue{MsgPack: mp}, config)
}

func rpcFailure() []Diagnostic {
	return []Diagnostic{{Code: "TFCK-V009", Severity: "deferred", Message: "Provider RPC validation did not complete."}}
}

func validate5(ctx context.Context, p tf5client.TFProtoV5Client, name string, data bool, config *v5.DynamicValue, displayConfig cty.Value) []Diagnostic {
	var ds []*v5.Diagnostic
	if name == configName && !data {
		res, err := p.PrepareProviderConfig(ctx, &v5.PrepareProviderConfigRequest{Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	} else if data {
		res, err := p.ValidateDataSourceConfig(ctx, &v5.ValidateDataSourceConfigRequest{TypeName: name, Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	} else if ephemeral, ok := strings.CutPrefix(name, "ephemeral."); ok {
		res, err := p.ValidateEphemeralResourceConfig(ctx, &v5.ValidateEphemeralResourceConfigRequest{TypeName: ephemeral, Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	} else {
		res, err := p.ValidateResourceTypeConfig(ctx, &v5.ValidateResourceTypeConfigRequest{
			TypeName: name, Config: config,
			ClientCapabilities: &v5.ValidateResourceTypeConfigClientCapabilities{WriteOnlyAttributesAllowed: true},
		})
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
		out = append(out, rpcDiagnostic(d.Severity == v5.DiagnosticSeverityWarning, d.Attribute, d.Summary, d.Detail, displayConfig))
	}
	return out
}

func validate6(ctx context.Context, p tf6client.TFProtoV6Client, name string, data bool, config *v6.DynamicValue, displayConfig cty.Value) []Diagnostic {
	var ds []*v6.Diagnostic
	if name == configName && !data {
		res, err := p.ValidateProviderConfig(ctx, &v6.ValidateProviderConfigRequest{Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	} else if data {
		res, err := p.ValidateDataResourceConfig(ctx, &v6.ValidateDataResourceConfigRequest{TypeName: name, Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	} else if ephemeral, ok := strings.CutPrefix(name, "ephemeral."); ok {
		res, err := p.ValidateEphemeralResourceConfig(ctx, &v6.ValidateEphemeralResourceConfigRequest{TypeName: ephemeral, Config: config})
		if err != nil || res == nil || ctx.Err() != nil {
			return rpcFailure()
		}
		ds = res.Diagnostics
	} else {
		res, err := p.ValidateResourceConfig(ctx, &v6.ValidateResourceConfigRequest{
			TypeName: name, Config: config,
			ClientCapabilities: &v6.ValidateResourceConfigClientCapabilities{WriteOnlyAttributesAllowed: true},
		})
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
		out = append(out, rpcDiagnostic(d.Severity == v6.DiagnosticSeverityWarning, d.Attribute, d.Summary, d.Detail, displayConfig))
	}
	return out
}

func rpcAttribute(step tftypes.AttributePathStep) (tftypes.AttributeName, bool) {
	if p, ok := step.(*tftypes.AttributeName); ok && p != nil {
		return *p, true
	}
	name, ok := step.(tftypes.AttributeName)
	return name, ok
}

// Only attribute names enter the reported path; collection keys are lookup-only.
func rpcDiagnostic(warn bool, path *tftypes.AttributePath, summary, detail string, config cty.Value) Diagnostic {
	d := Diagnostic{Code: "TFCK-V010", Severity: "error", Message: "Provider rejected this configuration."}
	if warn {
		d.Severity, d.Message = "warning", "Provider returned a configuration warning."
	}
	v := config
	var names []string
	if path != nil {
		d.rpcPath = path
		steps := path.Steps()
		for _, step := range steps {
			var at cty.PathStep
			if name, ok := rpcAttribute(step); ok {
				if !hclsyntax.ValidIdentifier(string(name)) {
					names = append(names, "\x00")
					v = cty.NilVal
					break
				}
				names = append(names, string(name))
				at = cty.GetAttrStep{Name: string(name)}
			}
			switch s := step.(type) {
			case tftypes.ElementKeyString:
				at = cty.IndexStep{Key: cty.StringVal(string(s))}
			case tftypes.ElementKeyInt:
				at = cty.IndexStep{Key: cty.NumberIntVal(int64(s))}
			}
			if at != nil && v != cty.NilVal && v.IsKnown() {
				v, _ = at.Apply(v)
			} else {
				v = cty.NilVal
			}
		}
		d.topLevel = !warn && len(steps) == 1 && len(names) == 1 && names[0] != "\x00"
	}
	d.Attribute = strings.Join(names, ".")
	if config != cty.NilVal {
		d.ProviderMessage = boundedProviderText(strings.TrimSpace(cleanProviderText(summary) + " " + cleanProviderText(detail)))
		d.Actual = cleanProviderText(Display(v))
	}
	return d
}

func (b *block) rpcSource(blocks NestedBlocks, path *tftypes.AttributePath) int {
	source := 0
	if len(blocks) == 0 || path == nil {
		return source
	}
	for steps := path.Steps(); len(steps) > 0; {
		name, ok := rpcAttribute(steps[0])
		group := blocks[string(name)]
		if !ok || !hclsyntax.ValidIdentifier(string(name)) || len(group.Instances) == 0 || len(steps) == 1 {
			break
		}
		f := b.fields[string(name)].blockForm()
		if f.nested == nil {
			break
		}
		steps = steps[1:]
		var selector tftypes.AttributePathStep
		if _, attr := rpcAttribute(steps[0]); !attr {
			selector, steps = steps[0], steps[1:]
		}
		item := group.rpcInstance(f.mode, selector)
		if item == nil || item.Source == 0 {
			break
		}
		source, b, blocks = item.Source, f.nested, item.Children
	}
	return source
}

func (g BlockGroup) rpcInstance(mode string, selector tftypes.AttributePathStep) *BlockInstance {
	var match *BlockInstance
	switch key := selector.(type) {
	case tftypes.ElementKeyInt:
		if mode == "list" {
			if key < 0 || int64(key) >= int64(len(g.Instances)) {
				return nil
			}
			match = &g.Instances[int(key)]
		}
	case tftypes.ElementKeyString:
		if mode == "map" {
			for i := range g.Instances {
				item := &g.Instances[i]
				label, known := item.labelKey()
				if item.Sample || !known {
					continue
				}
				if label == string(key) {
					if match != nil {
						return nil
					}
					match = item
				} else if len(g.Instances) == 1 {
					return nil
				}
			}
		}
	}
	if len(g.Instances) == 1 {
		return &g.Instances[0]
	}
	if match != nil && !match.Sample {
		return match
	}
	return nil
}

// A bare path may include spaces, so drop the remainder rather than guessing
// where the path ends. Quoted paths can be removed without losing nearby text.
const pathRoot = `(?:[a-z]:[/\\]|\\\\|/)`

var providerPath = regexp.MustCompile(`(?i)"` + pathRoot + `(?:[^"\\]|\\.)*"|'` + pathRoot + `[^']*'|(^|[^[:alnum:]_/\\])` + pathRoot + `.*`)

func cleanProviderText(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		default:
			return r
		}
	}, s)
	return strings.TrimSpace(providerPath.ReplaceAllString(s, "${1}<path>"))
}

func boundedProviderText(s string) string {
	const limit = 1024
	if utf8.RuneCountInString(s) > limit {
		return string([]rune(s)[:limit-3]) + "..."
	}
	return s
}
