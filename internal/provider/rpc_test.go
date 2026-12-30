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

	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/zclconf/go-cty/cty"
)

// Reuse the test executable as a failing plugin. This exercises startup even
// on hosts that do not allow provider sockets.
func TestMain(m *testing.M) {
	if marker := os.Getenv("TFCK_TEST_ABORT_MARKER"); marker != "" && os.Getenv("TF_PLUGIN_MAGIC_COOKIE") != "" {
		if err := os.Mkdir(marker, 0700); err != nil {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "private provider detail")
		fmt.Println("invalid handshake with private data")
		os.Exit(1)
	}
	os.Exit(m.Run())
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
		if len(ds) == 0 || ds[0].Code != "TFCK-V010" || ds[0].Severity != "error" || ds[0].Attribute != tc.field || ds[0].Message != "Provider rejected this configuration." {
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
	if len(ds) != 1 || ds[0].Code != "TFCK-V010" || ds[0].Severity != "error" || ds[0].Message != "Provider rejected this configuration." {
		t.Fatal("SDKv2 validator did not return one redacted error")
	}
	r.Close()
	if len(r.clients) != 0 || r.schema("local_file").rpc != nil {
		t.Fatal("SDKv2 client did not detach")
	}
}
