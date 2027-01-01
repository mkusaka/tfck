package provider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/hashicorp/go-plugin"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/zclconf/go-cty/cty"
	"golang.org/x/mod/sumdb/dirhash"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
)

const provider32Address = "registry.terraform.io/example/sample"

type provider32Plugin struct{ plugin.NetRPCUnsupportedPlugin }

func (provider32Plugin) GRPCServer(*plugin.GRPCBroker, *grpc.Server) error { return nil }

func (provider32Plugin) GRPCClient(context.Context, *plugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, status.Error(codes.Unimplemented, "server only")
}

// Use the client's registered wire descriptors: importing tf5server or tf6server
// would register the same protocol messages twice in the test executable.
func provider32Serve(mode string) int {
	version := 6
	if strings.HasPrefix(mode, "v5") {
		version = 5
	}
	if path := os.Getenv("TFCK_PROVIDER32_PIDS"); path != "" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return 2
		}
		_, err = fmt.Fprintln(f, os.Getpid())
		if closeErr := f.Close(); err != nil || closeErr != nil {
			return 2
		}
	}
	name := protoreflect.FullName(fmt.Sprintf("tfplugin%d.Provider", version))
	d, err := protoregistry.GlobalFiles.FindDescriptorByName(name)
	if err != nil {
		return 2
	}
	methods := d.(protoreflect.ServiceDescriptor).Methods()
	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: plugin.HandshakeConfig{
			MagicCookieKey: "TF_PLUGIN_MAGIC_COOKIE", MagicCookieValue: os.Getenv("TF_PLUGIN_MAGIC_COOKIE"),
		},
		VersionedPlugins: map[int]plugin.PluginSet{version: {"provider": provider32Plugin{}}},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			return grpc.NewServer(append(opts, grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
				full, _ := grpc.MethodFromServerStream(stream)
				method, ok := strings.CutPrefix(full, "/"+string(name)+"/")
				m := methods.ByName(protoreflect.Name(method))
				if !ok || m == nil {
					return status.Error(codes.Unimplemented, full)
				}
				in, out := dynamicpb.NewMessage(m.Input()), dynamicpb.NewMessage(m.Output())
				if err := stream.RecvMsg(in); err != nil {
					return err
				}
				text, err := provider32Reply(mode, method, in)
				if err != nil {
					return err
				}
				if err := prototext.Unmarshal([]byte(text), out); err != nil {
					return status.Error(codes.Internal, err.Error())
				}
				return stream.SendMsg(out)
			}))...)
		},
	})
	return 0
}

func provider32Reply(mode, method string, in *dynamicpb.Message) (string, error) {
	field := func(m protoreflect.Message, name protoreflect.Name) protoreflect.Value {
		return m.Get(m.Descriptor().Fields().ByName(name))
	}
	var summary string
	switch method {
	case "GetProviderSchema", "GetSchema":
		if mode == "schema-error" || mode == "v5-error" {
			return "", status.Error(codes.Internal, "private failure")
		}
		name := "name"
		if mode == "invalid" {
			name = ""
		}
		schema := fmt.Sprintf(`{block: {attributes: {name: %q type: '\"string\"' optional: true}}}`, name)
		resp := `provider: ` + schema + ` resource_schemas: {key: "sample_item" value: ` + schema + `}`
		if mode != "v5" {
			for _, group := range []string{"data_source_schemas", "ephemeral_resource_schemas"} {
				resp += ` ` + group + `: {key:"sample_item" value: ` + schema + `}`
			}
			resp += ` action_schemas: {key:"sample_item" value:{schema: ` + schema + `}}`
		}
		return resp, nil
	case "GetResourceIdentitySchemas", "StopProvider", "Stop":
		return "", nil
	case "ValidateProviderConfig", "PrepareProviderConfig":
		summary = "config"
	case "ValidateDataResourceConfig", "ValidateDataSourceConfig":
		summary = "data " + field(in, "type_name").String()
	case "ValidateEphemeralResourceConfig":
		summary = "ephemeral " + field(in, "type_name").String()
	case "ValidateResourceConfig":
		if field(in, "type_name").String() != "sample_item" || !field(field(in, "client_capabilities").Message(), "write_only_attributes_allowed").Bool() || len(field(field(in, "config").Message(), "msgpack").Bytes()) == 0 {
			return "", status.Error(codes.InvalidArgument, "invalid resource request")
		}
		summary = "resource"
	default:
		return "", status.Error(codes.Unimplemented, method)
	}
	if mode == "v5" {
		return fmt.Sprintf(`diagnostics:{severity: WARNING summary: %q}`, summary), nil
	}
	return fmt.Sprintf(`diagnostics:{severity: ERROR summary: %q detail: "'/private/value'" attribute: {steps:{attribute_name:"name"}}}`, summary), nil
}

func provider32Executable(t *testing.T, mode string) string {
	t.Helper()
	t.Setenv("TFCK_PROVIDER32_PLUGIN", mode)
	t.Setenv("TFCK_CACHE_DIR", t.TempDir())
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

func provider32PIDs(t *testing.T, path string, want int) []int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, text := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(text)
		if err != nil || pid <= 0 {
			t.Fatalf("invalid plugin PID %q", text)
		}
		pids = append(pids, pid)
	}
	if len(pids) != want {
		t.Fatalf("started %d plugin processes, want %d", len(pids), want)
	}
	return pids
}

func TestProvider32LiveAddressAndClose(t *testing.T) {
	bin := provider32Executable(t, "v6")
	r := &Registry{types: make(map[string]*block)}
	t.Cleanup(r.Close)
	pidFile := filepath.Join(t.TempDir(), "pids")
	t.Setenv("TFCK_PROVIDER32_PIDS", pidFile)
	addressed := provider32Address + "=" + bin
	if err := r.Attach(t.Context(), addressed, addressed); err != ErrDuplicateProvider || len(r.clients) != 1 {
		t.Fatalf("duplicate attach: %v, %d retained", err, len(r.clients))
	}
	conn := r.clients[0]
	defer conn.raw.Kill()
	pids := provider32PIDs(t, pidFile, 2)
	var active int
	for _, pid := range pids {
		if syscall.Kill(pid, 0) == nil {
			active++
		}
	}
	if active != 1 {
		t.Fatalf("duplicate attach left %d live processes, want one", active)
	}
	v := cty.ObjectVal(map[string]cty.Value{"name": cty.StringVal("example")})
	for _, tc := range []struct{ name, summary string }{
		{configName, "config"}, {"sample_item", "resource"}, {"data.sample_item", "data sample_item"},
		{"ephemeral.sample_item", "ephemeral sample_item"},
	} {
		b := r.schema(ResourceKey(provider32Address, tc.name))
		if b == nil || b.rpc == nil || !b.ty.Equals(v.Type()) {
			t.Fatalf("%s: missing typed live validation", tc.name)
		}
		for _, show := range []bool{false, true} {
			ds := b.rpc(t.Context(), tc.name, v, b.ty, show)
			if len(ds) != 1 || ds[0].Code != "TFCK-V010" || ds[0].Attribute != "name" || ds[0].Severity != "error" {
				t.Fatalf("%s: %v", tc.name, ds)
			}
			if d := ds[0]; show && (d.ProviderMessage != tc.summary+" <path>" || d.Actual != `"example"`) || !show && d.Details != (Details{}) {
				t.Fatalf("%s details=%t: %+v", tc.name, show, d)
			}
		}
	}
	if ds := conn.validate(t.Context(), "data."+configName, v, v.Type(), true); len(ds) != 1 || ds[0].ProviderMessage != "data "+configName+" <path>" {
		t.Fatalf("v6 data dispatch: %v", ds)
	}
	if b := r.schema(ResourceKey(provider32Address, "action.sample_item")); b == nil || b.rpc != nil {
		t.Fatal("an action has a schema but no resource-validation RPC")
	}
	if got := conn.validate(t.Context(), "sample_item", cty.True, v.Type(), true); !slices.Equal(got, rpcFailure()) {
		t.Fatalf("unencodable config reached the plugin: %v", got)
	}
	view, err := r.WithProviderSources(map[string]bool{provider32Address: true})
	if err != nil {
		t.Fatal(err)
	}
	view.Close()
	if r.schema(ConfigurationKey(provider32Address)).rpc == nil {
		t.Fatal("a workspace view closed shared provider connections")
	}
	cancel := conn.cancel
	canceled := false
	conn.cancel = func() { canceled = true; cancel() }
	r.Close()
	if !canceled {
		t.Fatal("Close did not release the provider lifetime context")
	}
	for _, pid := range pids {
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Errorf("provider process still exists after Close: %v", err)
		}
	}
	if len(r.clients) != 0 || len(r.attached) != 0 || view.schema(ConfigurationKey(provider32Address)).rpc != nil {
		t.Fatal("closing the owner did not clear live validation from its views")
	}
	if got := conn.validate(t.Context(), configName, v, v.Type(), true); !slices.Equal(got, rpcFailure()) {
		t.Fatalf("validation succeeded after Close: %v", got)
	}
}

func TestProvider32LivePlainAndAnonymous(t *testing.T) {
	bin := provider32Executable(t, "v5")
	plain, anon := filepath.Join(t.TempDir(), "terraform-provider-SAMPLE.EXE"), filepath.Join(t.TempDir(), "anonymous")
	for _, path := range []string{plain, anon} {
		if err := os.Symlink(bin, path); err != nil {
			t.Fatal(err)
		}
	}
	r := &Registry{types: make(map[string]*block), plain: map[string][]map[string]*block{"sample": {{"stale_item": {}}}}}
	t.Cleanup(r.Close)
	if err := r.Attach(t.Context(), plain); err != nil {
		t.Fatal(err)
	}
	key := ResourceKey(provider32Address, "sample_item")
	view, err := r.WithProviderSources(map[string]bool{provider32Address: true})
	if err != nil || !r.NeedsProviderSources() || r.schema("stale_item") != nil || view.schema(key) == nil || view.schema(ConfigurationKey(provider32Address)) == nil {
		t.Fatalf("plain executable did not replace stale fallback and bind its provider: %v", err)
	}
	if files, err := os.ReadDir(schemaCacheDir()); err != nil || len(files) != 0 {
		t.Fatalf("explicit binary attachment wrote to the schema cache: %v, %v", files, err)
	}
	conn := r.clients[0]
	cfg := cty.ObjectVal(map[string]cty.Value{"name": cty.NullVal(cty.String)})
	for _, tc := range []struct{ name, want string }{{configName, "config"}, {"data." + configName, "data " + configName}} {
		if ds := conn.validate(t.Context(), tc.name, cfg, cfg.Type(), true); len(ds) != 1 || ds[0].Severity != "warning" || ds[0].ProviderMessage != tc.want {
			t.Fatalf("v5 %s: %v", tc.name, ds)
		}
	}
	b := view.schema(key)
	if err := r.Attach(t.Context(), plain); err != nil {
		t.Fatal(err)
	}
	if _, err := r.WithProviderSources(map[string]bool{provider32Address: true}); err != ErrDuplicateProvider {
		t.Fatalf("two plain binaries with the same identity should not bind: %v", err)
	}
	r.Close()
	if b.rpc != nil {
		t.Fatal("plain validator survived Close")
	}

	r = &Registry{types: map[string]*block{"sample_item": {ty: cty.EmptyObject}}}
	t.Cleanup(r.Close)
	if err := r.Attach(t.Context(), anon, anon); err != invalidSchema || len(r.clients) != 1 || r.types[configName] != nil || r.schema("sample_item") == nil {
		t.Fatalf("anonymous duplicate or unaddressed provider configuration: %v", err)
	}
}

func TestProvider32DiscoveredCache(t *testing.T) {
	bin := provider32Executable(t, "v6")
	t.Setenv("TFCK_PROVIDER32_BINARY", bin)
	t.Setenv("TF_DATA_DIR", "")
	root := t.TempDir()
	const version = "1.0.0"
	hash := func(data string, script string) string {
		t.Helper()
		dir := filepath.Join(root, data, "providers", provider32Address, version, runtime.GOOS+"_"+runtime.GOARCH)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "terraform-provider-sample"), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		sum, err := dirhash.HashDir(dir, "", dirhash.Hash1)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	primary := hash(".terraform", `exec "$TFCK_PROVIDER32_BINARY"`)
	fallback := hash(OwnDataDir, "exit 1")
	lock := fmt.Sprintf("provider %q {\n version = %q\n hashes = [%q, %q]\n}\n", provider32Address, version, primary, fallback)
	if err := os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte(lock), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ mode, warning string }{
		{"v6", ""}, {"v6", "cannot write schema cache"}, {"invalid", "invalid or ambiguous provider schema"},
		{"schema-error", "provider startup or schema retrieval failed"}, {"v5-error", "provider startup or schema retrieval failed"},
	} {
		t.Run(tc.warning, func(t *testing.T) {
			t.Setenv("TFCK_PROVIDER32_PLUGIN", tc.mode)
			pidFile := filepath.Join(t.TempDir(), "pids")
			t.Setenv("TFCK_PROVIDER32_PIDS", pidFile)
			if tc.warning == "cannot write schema cache" {
				t.Setenv("TFCK_CACHE_DIR", filepath.Join(root, ".terraform.lock.hcl"))
			}
			r := &Registry{types: make(map[string]*block)}
			t.Cleanup(r.Close)
			cached, warnings, err := r.AttachDiscovered(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			if tc.warning != "" {
				if len(cached) != 0 || len(warnings) != 1 || warnings[0].Error() != "Provider "+provider32Address+": "+tc.warning {
					t.Fatalf("cached=%v warnings=%v", cached, warnings)
				}
				if tc.mode != "v6" {
					if pid := provider32PIDs(t, pidFile, 1)[0]; syscall.Kill(pid, 0) != syscall.ESRCH || len(r.clients) != 0 {
						t.Fatal("failed schema retrieval left a live connection")
					}
				}
				return
			}
			if len(warnings) != 0 || !slices.Equal(cached, []string{provider32Address + " " + version}) {
				t.Fatalf("cached=%v warnings=%v", cached, warnings)
			}
			offline, closeView := (&Registry{}).WithCachedSchemas(t.Context(), root)
			defer closeView()
			if b := offline.schema(ResourceKey(provider32Address, "sample_item")); b == nil || b.rpc != nil || !b.ty.HasAttribute("name") {
				t.Fatal("cached schema did not load independently of the live plugin")
			}
		})
	}
}

func TestProvider32LaunchLifetime(t *testing.T) {
	bin := provider32Executable(t, "v6")
	for _, canceled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		conn, stop, err := launch(ctx, bin)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.close)
		if canceled {
			cancel()
		}
		if timely := stop(); timely == canceled || stop() {
			t.Fatalf("stop after parent canceled=%t: first stop reported %t", canceled, timely)
		}
	}
}

func TestProvider32RPCPartialPaths(t *testing.T) {
	root := tftypes.NewAttributePath()
	cfg := cty.ObjectVal(map[string]cty.Value{"one": cty.UnknownVal(cty.Object(map[string]cty.Type{"two": cty.String}))})
	d := rpcDiagnostic(false, root.WithAttributeName("one").WithAttributeName("two"), "", "", cfg)
	if d.Actual != "" || d.Attribute != "one.two" || d.topLevel {
		t.Fatal(d)
	}
	leaf := &block{}
	attrs := &block{fields: map[string]field{"child": {nested: leaf, mode: "single", isBlock: true}, "bad.name": {nested: leaf, mode: "single", isBlock: true}}}
	b := &block{fields: map[string]field{"outer": {nested: attrs, mode: "single", isBlock: true}}}
	blocks := NestedBlocks{"outer": {Instances: []BlockInstance{{Source: 4, Children: NestedBlocks{
		"child": {Instances: []BlockInstance{{Children: nil}}}, "bad.name": {Instances: []BlockInstance{{Source: 9}}},
	}}}}}
	outer := root.WithAttributeName("outer")
	for _, path := range []*tftypes.AttributePath{outer.WithAttributeName("bad.name").WithAttributeName("leaf"), outer.WithAttributeName("child").WithAttributeName("leaf"), outer.WithAttributeName("absent").WithAttributeName("leaf")} {
		if got := b.rpcSource(blocks, path); got != 4 {
			t.Errorf("%s: got %d, want closest addressable parent", path, got)
		}
	}
	if b.rpcSource(blocks, nil) != 0 || b.rpcSource(nil, outer.WithAttributeName("child")) != 0 {
		t.Fatal("missing location yielded a source")
	}
	g := BlockGroup{Instances: []BlockInstance{
		{Label: cty.StringVal("a"), Sample: true}, {Label: cty.StringVal("a"), Source: 5}, {Label: cty.StringVal("b"), Source: 6},
	}}
	if got := g.rpcInstance("map", tftypes.ElementKeyString("a")); got == nil || got.Source != 5 {
		t.Fatalf("representative shadowed concrete map element: %+v", got)
	}
}

func FuzzProvider32RPCPath(f *testing.F) {
	f.Add("items", "hidden-key", "value", "example", false)
	f.Add("not.valid", "", "value", "", true)
	f.Fuzz(func(t *testing.T, first, key, last, actual string, warn bool) {
		if len(first)+len(key)+len(last)+len(actual) > 2048 {
			return
		}
		path := tftypes.NewAttributePath().WithAttributeName(first).WithElementKeyString(key).WithAttributeName(last)
		d := rpcDiagnostic(warn, path, actual, actual, cty.NilVal)
		if d.Details != (Details{}) || d.topLevel || (d.Severity == "warning") != warn || d.Code != "TFCK-V010" {
			t.Fatalf("invalid diagnostic for redacted nested path: %+v", d)
		}
	})
}
