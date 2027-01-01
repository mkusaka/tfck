package provider

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/mkusaka/tfck/internal/testutil"
	"github.com/zclconf/go-cty/cty"
)

func TestProvider32FieldsAndSourcePriority(t *testing.T) {
	const name = "sample_item"
	key := ResourceKey(provider32Address, name)
	_, b := provider32Registry(t, &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"size": {AttributeType: cty.String, Required: true, Description: "Valid values: SMALL, LARGE."},
			"id":   {AttributeType: cty.String, Computed: true},
			"past": {AttributeType: cty.String, Optional: true, Deprecated: true},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"nested": {NestingMode: "list", MinItems: 1, Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
			"mode": {AttributeType: cty.String, Optional: true, Description: "Valid values: READ, WRITE."},
			"peer": {AttributeType: cty.String, Optional: true},
		}}}},
	})
	r := &Registry{types: map[string]*block{key: b}}
	r.WithSource(SourceFacts{Types: map[string]source.Facts{key: {
		Defaults: map[string]string{"nested.mode": `"read"`},
		Replace:  []string{"nested.mode"},
		Limits: map[string][]source.Limit{
			"size":        {{Kind: "enum", Values: []string{"LARGE"}}},
			"nested.mode": {{Kind: "required_with", Fields: []string{"peer"}}},
		},
	}}})
	root := []Field{{Name: "nested", Required: true, Block: true}, {Name: "size", Required: true, Type: "string", Values: []string{"LARGE"}}}
	const expectation = "set mode when any of these are set: peer"
	nested := []Field{{Name: "mode", Type: "string", Values: []string{"READ", "WRITE"}, Limit: expectation, Replaces: true, Default: `"read"`}, {Name: "peer", Type: "string", Limit: expectation}}
	if got := r.Fields(key, nil); !reflect.DeepEqual(got, root) || r.PlainAttribute(key, "nested") || !r.PlainAttribute(key, "size") {
		t.Fatalf("root configuration fields: %+v", got)
	}
	if got := r.Fields(key, []string{"nested"}); !reflect.DeepEqual(got, nested) {
		t.Fatalf("nested configuration fields: %+v", got)
	}
	blocks := NestedBlocks{"nested": {Instances: []BlockInstance{{Value: cty.ObjectVal(map[string]cty.Value{"peer": cty.StringVal("value")})}}}}
	attr := map[string]cty.Value{"size": cty.StringVal("LARGE"), "nested": cty.DynamicVal}
	if got := r.ValidateBlocks(t.Context(), key, attr, blocks); len(got) != 1 || got[0].Code != "TFCK-V007" || got[0].Attribute != "nested.mode" {
		t.Fatalf("nested peer did not require nested.mode: %v", got)
	}
	if got := r.Constraints(key, "size"); len(got) != 1 || !slices.Equal(got[0].Values, []string{"LARGE"}) {
		t.Fatalf("lost source-owned permitted values: %v", got)
	}
}

func TestProvider32CatalogPinStates(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "catalog.json")
	const version = "1.2.3"
	const name = "sample_item"
	text := fmt.Sprintf(`{"version":1,"provenance":{%q:{"provider":"registry.terraform.io/Example/SAMPLE","version":%q,"sha256":%q}},"resources":{%q:{"name":[{"kind":"enum","values":["one"]}]}}}`, name, version, strings.Repeat("0", 64), name)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Load("", path)
	if err != nil {
		t.Fatal(err)
	}
	key, other := ResourceKey(provider32Address, name), ResourceKey("registry.terraform.io/other/sample", name)
	for _, tc := range []struct {
		pins map[string]string
		code string
	}{
		{map[string]string{}, "TFCK-V007"}, {map[string]string{provider32Address: version}, "TFCK-V007"},
		{map[string]string{provider32Address: "2.0.0"}, "TFCK-V011"}, {nil, "TFCK-V011"},
	} {
		view := r.WithProviderPins(tc.pins)
		attrs := map[string]cty.Value{"name": cty.StringVal("two")}
		if ds := view.Validate(t.Context(), key, attrs); len(ds) != 1 || ds[0].Code != tc.code || len(view.Validate(t.Context(), other, attrs)) != 0 {
			t.Fatalf("pins=%v: %v; want only %s for the selected provider", tc.pins, ds, tc.code)
		}
		blocked := tc.code == "TFCK-V011"
		_, _, staleCheck := view.DiagnosticProvenance(key, "TFCK-V007")
		address, pin, has := view.DiagnosticProvenance(key, tc.code)
		if view.CatalogAvailable(key) == blocked || staleCheck == blocked || !has || address != provider32Address || pin != version {
			t.Fatalf("pins=%v do not match the catalog's reported provenance", tc.pins)
		}
	}
	if !r.HasVersionedCatalog() || (&Registry{}).HasVersionedCatalog() {
		t.Fatal("unversioned catalog would trigger unnecessary lockfile checks")
	}
}

func TestProvider32OfflineSchemaPrecedence(t *testing.T) {
	address := provider32Address
	key := ResourceKey(address, "sample_item")
	live := &block{ty: cty.Object(map[string]cty.Type{"live": cty.String}), rpc: func(context.Context, string, cty.Value, cty.Type, bool) []Diagnostic { return nil }}
	offline := &block{ty: cty.EmptyObject}
	r := &Registry{
		types: map[string]*block{key: offline, ConfigurationKey(address): offline, "terraform_missing": offline},
		plain: map[string][]map[string]*block{"sample": {{"sample_item": live}}},
	}
	view, err := r.WithProviderSources(map[string]bool{address: true})
	if err != nil || view.schema(key) != live || r.schema(key) != offline {
		t.Fatalf("live provider overrode the wrong snapshot: %v", err)
	}
	if r.schema("terraform_missing") != nil {
		t.Fatal("anonymous executable masqueraded as the builtin provider")
	}
	if d, missing := view.MissingType(ResourceKey(address, "provider")); !missing || d.Suggestion != "" {
		t.Fatalf("missing resource offered a provider configuration as a repair: %+v, %t", d, missing)
	}
	view, err = r.WithProviderSources(map[string]bool{address: true, "registry.terraform.io/other/sample": true})
	if err != nil || view.schema(key) != offline || len(view.bindings) != 1 || view.bindings["sample"] != "" {
		t.Fatalf("ambiguous declaration bound a plain provider: %v", err)
	}
}

func TestProvider32SourceRetryAndResponseClose(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", t.TempDir())
	const version = "1.0.0"
	root := t.TempDir()
	lockFile(t, root, provider32Address, version)
	if err := writeSchemaCache(t.Context(), cacheIdentity{provider32Address, version, cacheTestHash, schemaCacheFormat}, &typ.GetProviderSchemaResponse{
		ResourceTypes: map[string]tfjson.Schema{
			"sample_empty": {Block: &tfjson.SchemaBlock{}},
			"sample_item":  {Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"mode": {AttributeType: cty.String, Optional: true}}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	archive := testutil.SourceArchive(t, map[string]string{
		"go.mod": "module example.com/provider\nrequire example.com/sdk v1.0.0\n",
		"enum/enum.go": `package enum
import "github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
type valueser[T any] interface { ~string; Values() []T }
func Values[T valueser[T]]() []string { var t T; return nil }
func Validate[T valueser[T]]() schema.SchemaValidateFunc { return validation.StringInSlice(Values[T](), false) }
`,
		"item.go": `package provider
import ("example.com/provider/enum"; "example.com/sdk/types")
var items = map[string]*schema.Resource{"sample_item": item()}
func item() *schema.Resource { return &schema.Resource{Schema: map[string]*schema.Schema{
	"mode": {Type: schema.TypeString, Optional: true, ValidateFunc: enum.Validate[types.Mode]()},
}} }
`,
	}).Bytes()
	client := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = client })
	var bodies []*provider32Body
	http.DefaultClient = &http.Client{Transport: transport(func(req *http.Request) *http.Response {
		code, body := http.StatusOK, ""
		switch req.URL.Host {
		case publicRegistry:
			body = `{"source":"https://github.com/example/sample","tag":"v1.0.0"}`
		case "codeload.github.com":
			body = string(archive)
		case "proxy.golang.org":
			code = http.StatusNotFound
		default:
			t.Errorf("unexpected mocked URL: %s", req.URL)
			code = http.StatusNotFound
		}
		b := &provider32Body{Reader: strings.NewReader(body)}
		bodies = append(bodies, b)
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: b}
	})}
	var log bytes.Buffer
	if err := ReadProviderSources(t.Context(), root, "", &log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "Some lists of values are unavailable. Run the command again") {
		t.Fatalf("partial result gave no retry instruction: %s", log.String())
	}
	if _, partial := readReplacements(provider32Address, version); !partial {
		t.Fatal("incomplete enum lists marked as final")
	}
	if b, err := download(t.Context(), "https://proxy.golang.org/missing"); b != nil || err == nil {
		t.Fatalf("missing HTTP response treated as success: %v %v", b, err)
	}
	for i, body := range bodies {
		if !body.closed {
			t.Errorf("HTTP body %d was not closed", i)
		}
	}
}

type provider32Body struct {
	io.Reader
	closed bool
}

func (b *provider32Body) Close() error { b.closed = true; return nil }

func FuzzProvider32ReplacementCache(f *testing.F) {
	const version = "1.0.0"
	f.Setenv("TFCK_CACHE_DIR", f.TempDir())
	path := replacementPath(provider32Address, version)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.Fatal(err)
	}
	f.Add(string(mustCacheJSON(f, replacementFile{provider32Address, version, replacementFormat, map[string]source.Facts{"sample_item": {Replace: []string{"name"}}}, true})))
	f.Add("null")
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 2048 {
			return
		}
		// Avoid retaining every fuzz input in the process-wide decode cache.
		decodedReplacements.Clear()
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		facts, partial := readReplacements(provider32Address, version)
		if facts == nil {
			return
		}
		if err := writeReplacements(lockedProvider{address: provider32Address, version: version}, facts, partial); err != nil {
			t.Fatal(err)
		}
		decodedReplacements.Clear()
		if other, pending := readReplacements(provider32Address, version); !reflect.DeepEqual(other, facts) || pending != partial {
			t.Fatalf("replacement facts did not round trip: %v %t vs %v %t", facts, partial, other, pending)
		}
	})
}
