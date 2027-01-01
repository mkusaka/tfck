package provider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/mkusaka/tfck/internal/testutil"
	"github.com/zclconf/go-cty/cty"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv("TFCK_PROVIDER32_PLUGIN"); mode != "" && os.Getenv("TF_PLUGIN_MAGIC_COOKIE") != "" {
		os.Exit(provider32Serve(mode))
	}
	if marker := os.Getenv("TFCK_TEST_ABORT_MARKER"); marker != "" && os.Getenv("TF_PLUGIN_MAGIC_COOKIE") != "" {
		if err := os.Mkdir(marker, 0700); err != nil {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "private provider detail")
		fmt.Println("invalid handshake with private data")
		os.Exit(1)
	}
	os.Exit(testutil.WithSchemaCache(m.Run))
}

func TestFailedPluginStartup(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal("cannot locate test executable")
	}
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv("TFCK_TEST_ABORT_MARKER", marker)
	r, err := Load("testdata/aws-schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	before := r.schema("aws_sqs_queue")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.Attach(canceled, binary); err != errAttach {
		t.Fatal("unredacted or absent cancellation error")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("canceled attachment launched a plugin")
	}
	if err := r.Attach(t.Context(), binary); err != errAttach {
		t.Fatal("unredacted or absent startup error")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("plugin did not run")
	}
	if before == nil || r.schema("aws_sqs_queue") != before || len(r.clients) != 0 {
		t.Fatal("failed attachment mutated the registry")
	}
}

func TestLiveProvider(t *testing.T) {
	local, random := os.Getenv("TFCK_TEST_LOCAL"), os.Getenv("TFCK_TEST_RANDOM")
	if local == "" || random == "" {
		t.Skip("run integration.sh for provider handshakes")
	}
	binary := os.Getenv("TFCK_TEST_FIXTURE")
	if binary == "" {
		t.Skip("v6 provider fixture not configured")
	}
	catalog := filepath.Join(t.TempDir(), "catalog.json")
	f, err := os.Create(catalog)
	if err != nil {
		t.Fatal(err)
	}
	err = GenerateCatalog(f, "testdata/aws-manifest.json")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	r, err := Load("", catalog)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.Attach(t.Context(), local, random, binary); err != nil {
		t.Fatal(err)
	}
	view := r.WithProviderPins(map[string]string{"registry.terraform.io/hashicorp/aws": "5.0.0"})
	if view == r || view.CatalogAvailable("aws_sqs_queue") {
		t.Fatal("expected a view with a stale catalog")
	}
	if r.clients[0].raw.AsV5Client() == nil || r.clients[2].raw.AsV6Client() == nil {
		t.Fatal("unexpected protocol")
	}
	if r.Type("data.local_file") == cty.DynamicPseudoType {
		t.Fatal("missing data source schema")
	}
	if ds := r.Validate(t.Context(), "data.local_file", map[string]cty.Value{"filename": cty.UnknownVal(cty.String)}); len(ds) != 0 {
		t.Fatalf("data source validation: %v", ds)
	}
	for _, tc := range []struct {
		resource string
		attrs    map[string]cty.Value
		field    string
		invalid  cty.Value
	}{
		{"local_file", map[string]cty.Value{"filename": cty.StringVal("example.txt"), "content": cty.StringVal("example")}, "file_permission", cty.StringVal("9999")},
		{"random_string", map[string]cty.Value{"length": cty.NumberIntVal(10)}, "length", cty.NumberIntVal(0)},
		{"fixture_item", map[string]cty.Value{"label": cty.StringVal("ok")}, "label", cty.StringVal("sensitive")},
	} {
		if ds := r.Validate(t.Context(), tc.resource, tc.attrs); len(ds) != 0 {
			t.Fatalf("%s positive case: %v", tc.resource, ds)
		}
		tc.attrs[tc.field] = tc.invalid
		ds := view.Validate(t.Context(), tc.resource, tc.attrs)
		if len(ds) == 0 || ds[0].Code != "TFCK-V010" || ds[0].Severity != "error" || ds[0].Attribute != tc.field || ds[0].Message != "Provider rejected this configuration ("+tc.field+")." {
			t.Fatalf("%s negative case: %v", tc.resource, ds)
		}
	}
	ds := r.Validate(t.Context(), "fixture_item", map[string]cty.Value{"label": cty.StringVal("abort")})
	if !slices.Equal(ds, rpcFailure()) {
		t.Fatal("plugin termination must defer validation")
	}
	r.Close()
	if len(r.clients) != 0 || view.schema("local_file").rpc != nil || view.schema("random_string").rpc != nil || view.schema("fixture_item").rpc != nil {
		t.Fatal("close did not detach every client from the pinned view")
	}
}

func TestPathRedaction(t *testing.T) {
	p := tftypes.NewAttributePath().WithAttributeName("tags").WithElementKeyString("secret").WithAttributeName("value")
	if got := rpcDiagnostic(false, p, "", "", cty.NilVal).Attribute; got != "tags.value" {
		t.Fatal("unexpected path")
	}
}

func TestRPCBlockSources(t *testing.T) {
	leaf := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"field": {AttributeType: cty.String, Optional: true},
	}}
	child := &tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"inner": {NestingMode: "list", Block: leaf},
	}}
	b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"list": {NestingMode: "list", Block: child},
		"map":  {NestingMode: "map", Block: leaf},
		"set":  {NestingMode: "set", Block: leaf},
	}})
	if err != nil {
		t.Fatal(err)
	}
	item := func(id int) BlockInstance { return BlockInstance{Value: cty.EmptyObjectVal, Source: id} }
	first, second, sample := item(1), item(2), item(3)
	second.Value = cty.ObjectVal(map[string]cty.Value{"inner": cty.DynamicVal})
	innerSample := item(10)
	innerSample.Sample = true
	second.Children = NestedBlocks{"inner": {Instances: []BlockInstance{item(4), item(5), innerSample}, UnknownCount: true}}
	sample.Sample = true
	mapped, other := item(6), item(7)
	mapped.Label, other.Label = cty.StringVal("chosen-key"), cty.StringVal("other-key")
	groups := NestedBlocks{
		"list": {Instances: []BlockInstance{first, second, sample}, UnknownCount: true},
		"map":  {Instances: []BlockInstance{other, mapped}},
		"set":  {Instances: []BlockInstance{item(8), item(9)}},
	}
	attrs := map[string]cty.Value{"list": cty.DynamicVal.Mark("sensitive"), "map": cty.DynamicVal, "set": cty.DynamicVal}
	r := &Registry{types: map[string]*block{"example": b}}
	path := tftypes.NewAttributePath()
	for _, tc := range []struct {
		name, attribute string
		path            *tftypes.AttributePath
		source          int
		possible        bool
	}{
		{"list group", "list", path.WithAttributeName("list"), 0, false},
		{"list element", "list", path.WithAttributeName("list").WithElementKeyInt(1), 2, true},
		{"deep list", "list.inner.field", path.WithAttributeName("list").WithElementKeyInt(1).WithAttributeName("inner").WithElementKeyInt(1).WithAttributeName("field"), 5, true},
		{"missing deep index", "list.inner.field", path.WithAttributeName("list").WithElementKeyInt(1).WithAttributeName("inner").WithAttributeName("field"), 2, true},
		{"deep representative falls back to selected parent", "list.inner.field", path.WithAttributeName("list").WithElementKeyInt(1).WithAttributeName("inner").WithElementKeyInt(2).WithAttributeName("field"), 2, true},
		{"out of bounds", "list.inner.field", path.WithAttributeName("list").WithElementKeyInt(3).WithAttributeName("inner").WithAttributeName("field"), 0, true},
		{"representative", "list.inner.field", path.WithAttributeName("list").WithElementKeyInt(2).WithAttributeName("inner").WithAttributeName("field"), 0, true},
		{"second label", "map.field", path.WithAttributeName("map").WithElementKeyString("chosen-key").WithAttributeName("field"), 6, false},
		{"set", "set.field", path.WithAttributeName("set").WithElementKeyValue(tftypes.NewValue(tftypes.String, "set-value")).WithAttributeName("field"), 0, false},
		{"set numeric step", "set.field", path.WithAttributeName("set").WithElementKeyInt(1).WithAttributeName("field"), 0, false},
		{"invalid name", "", path.WithAttributeName("map").WithElementKeyString("chosen-key").WithAttributeName("not.a.name"), 6, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.rpc = func(_ context.Context, _ string, _ cty.Value, _ cty.Type, show bool) []Diagnostic {
				if show {
					t.Fatal("marked configuration allowed provider details")
				}
				return []Diagnostic{rpcDiagnostic(false, tc.path, "chosen-key", "set-value", cty.NilVal)}
			}
			ds := r.ValidateBlocks(t.Context(), "example", attrs, groups)
			message := "Provider rejected this configuration."
			if tc.attribute != "" {
				message = "Provider rejected this configuration (" + tc.attribute + ")."
			}
			severity := "error"
			if tc.name == "list group" {
				severity, message = "deferred", "Provider validation depends on an unknown block count (list)."
			}
			if len(ds) != 1 || ds[0].Source != tc.source || ds[0].Possible != tc.possible || ds[0].Severity != severity || ds[0].Message != message || ds[0].Details != (Details{}) || ds[0].rpcPath != nil {
				t.Fatal(ds)
			}
		})
	}

	// A set or representative can still locate an argument when there is only one candidate.
	for _, tc := range []struct {
		name, mode string
		item       BlockInstance
		selector   tftypes.AttributePathStep
	}{
		{"one set item", "set", item(8), tftypes.ElementKeyInt(99)},
		{"one representative", "list", sample, tftypes.ElementKeyInt(0)},
	} {
		g := BlockGroup{Instances: []BlockInstance{tc.item}}
		if got := g.rpcInstance(tc.mode, tc.selector); got == nil || got.Source != tc.item.Source {
			t.Fatal(tc.name, got)
		}
	}
}

func TestRPCDetails(t *testing.T) {
	field := tftypes.AttributeName("key")
	path := tftypes.NewAttributePathWithSteps([]tftypes.AttributePathStep{tftypes.AttributeName("items"), tftypes.ElementKeyInt(0), &field})
	config := cty.ObjectVal(map[string]cty.Value{"items": cty.TupleVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{"key": cty.StringVal("bad")})})})
	posix := filepath.ToSlash(filepath.Join(t.TempDir(), "file with spaces"))
	windows := strings.Join([]string{"C:", "private_marker", "file with spaces"}, string(rune(92)))
	unc := string(rune(92)) + string(rune(92)) + strings.Replace(windows, "C:", "server", 1)
	for _, filename := range []string{posix, windows, unc} {
		for _, text := range []string{"open " + filename, "open \"" + filename + "\" and retry", "open '" + filename + "' and retry"} {
			d := rpcDiagnostic(false, path, "Bad\x00 key\n", text+"\n"+strings.Repeat("x", 1200), config)
			if d.Attribute != "items.key" || d.Actual != `"bad"` || !strings.HasPrefix(d.ProviderMessage, "Bad key open ") || strings.Contains(d.ProviderMessage, "file with spaces") || strings.Contains(d.ProviderMessage, "private_marker") || utf8.RuneCountInString(d.ProviderMessage) > 1024 || strings.IndexFunc(d.ProviderMessage, unicode.IsControl) >= 0 {
				t.Fatal(d)
			}
		}
	}
	if d := rpcDiagnostic(false, path, "echo", "private_marker", cty.NilVal); d.Details != (Details{}) {
		t.Fatal("details for private resource")
	}
}

// The SDK and Framework releases export the same local_file type. Keep their
// registries separate so each validation necessarily uses its own executable.
func TestLiveSDK(t *testing.T) {
	binary := os.Getenv("TFCK_TEST_SDK")
	if binary == "" {
		t.Skip("run integration.sh for SDKv2")
	}
	r, _ := Load("", "")
	defer r.Close()
	if err := r.Attach(t.Context(), binary); err != nil {
		t.Fatal(err)
	}
	if r.clients[0].raw.AsV5Client() == nil || !r.Type("local_file").IsObjectType() {
		t.Fatal("SDKv2 protocol or schema mismatch")
	}
	attrs := map[string]cty.Value{"filename": cty.StringVal("sample"), "content": cty.StringVal("value"), "file_permission": cty.StringVal("0600")}
	if ds := r.Validate(t.Context(), "local_file", attrs); len(ds) != 0 {
		t.Fatal("SDKv2 unexpectedly rejected valid input")
	}
	attrs["file_permission"] = cty.StringVal("9999")
	ds := r.Validate(t.Context(), "local_file", attrs)
	if len(ds) != 1 || ds[0].Code != "TFCK-V010" || ds[0].Severity != "error" || ds[0].Message != "Provider rejected this configuration (file_permission)." {
		t.Fatal("SDKv2 validator did not return one redacted error")
	}
	r.Close()
	if len(r.clients) != 0 || r.schema("local_file").rpc != nil {
		t.Fatal("SDKv2 client did not detach")
	}
}

// The path of a provider diagnostic selects the value to show, and keys of
// collections never appear.
func TestRPCDiagnosticPaths(t *testing.T) {
	s := cty.StringVal
	config := cty.ObjectVal(map[string]cty.Value{
		"list": cty.ListVal([]cty.Value{s("a"), s("b")}), "map": cty.MapVal(map[string]cty.Value{"private": s("m")}),
		"unknown": cty.UnknownVal(cty.List(cty.String)),
	})
	root := tftypes.NewAttributePath()
	list := root.WithAttributeName("list")
	for _, tc := range []struct {
		path      *tftypes.AttributePath
		attribute string
		actual    string
		top       bool
	}{
		{list.WithElementKeyInt(1), "list", `"b"`, false},
		{root.WithAttributeName("map").WithElementKeyString("private"), "map", `"m"`, false},
		{root.WithAttributeName("unknown").WithElementKeyInt(0), "unknown", "", false},
		{list.WithElementKeyInt(7).WithAttributeName("x"), "list.x", "", false},
		// A placeholder that is not a name, so no message repeats it.
		{root.WithAttributeName("a b"), "\x00", "", false},
		{root.WithAttributeName("list"), "list", "", true},
	} {
		d := rpcDiagnostic(false, tc.path, "s", "d", config)
		if d.Attribute != tc.attribute || tc.actual != "" && d.Actual != tc.actual || d.topLevel != tc.top || strings.Contains(d.Attribute+d.Message, "private") {
			t.Errorf("%v: %q %q %v", tc.path, d.Attribute, d.Actual, d.topLevel)
		}
		if tc.actual == "" && (strings.Contains(d.Actual, "private") || d.Actual == `"a"`) {
			t.Error(tc.path, d.Actual)
		}
		if w := rpcDiagnostic(true, tc.path, "s", "d", config); w.topLevel || w.Severity != "warning" {
			t.Error(w)
		}
	}
	if got := printable("a\u200bb\tc\x07"); got != "ab c" {
		t.Fatalf("%q", got)
	}
	long := strings.Repeat("é", 1025)
	if got := boundedProviderText(long); got != strings.Repeat("é", 1021)+"..." || boundedProviderText(long[:2048]) != long[:2048] {
		t.Fatal(len(got))
	}
}
