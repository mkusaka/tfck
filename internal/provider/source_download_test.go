package provider

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/mkusaka/tfck/internal/testutil"
	"github.com/zclconf/go-cty/cty"
)

type transport func(*http.Request) *http.Response

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

// TestReadProviderSources follows a provider from the registry to GitHub, and
// to the module proxy for the lists that a dependency holds.
func TestReadProviderSources(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", filepath.Join(t.TempDir(), "schemas"))
	const address = publicRegistry + "/test/sample"
	attribute := func() *tfjson.SchemaAttribute {
		return &tfjson.SchemaAttribute{AttributeType: cty.String, Optional: true}
	}
	item := tfjson.Schema{Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"mode": attribute(), "name": attribute(), "arn": {AttributeType: cty.String, Computed: true}}}}
	config := tfjson.Schema{Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"region": attribute(), "label": attribute()}}}
	if err := writeSchemaCache(t.Context(), cacheIdentity{address, "1.0.0", cacheTestHash, schemaCacheFormat}, &typ.GetProviderSchemaResponse{
		Provider: config, ResourceTypes: map[string]tfjson.Schema{"sample_item": item},
	}); err != nil {
		t.Fatal(err)
	}
	var module bytes.Buffer
	z := zip.NewWriter(&module)
	for name, text := range map[string]string{
		"example.com/sdk@v1.0.0/types/enums.go":      "package types\ntype Mode string\nfunc (Mode) Values() []Mode { return []Mode{\"fast\", \"slow\"} }\n",
		"example.com/sdk@v1.0.0/types/enums_test.go": "package types\nfunc (Mode) Values() []Mode { return []Mode{\"test\"} }\n",
		"example.com/sdk@v1.0.0/types/deep/x.go":     "package deep\nfunc {",
		"example.com/sdk@v1.0.0/LICENSE":             strings.Repeat("text ", 1<<16),
	} {
		w, err := z.Create(name)
		if err == nil {
			_, err = io.WriteString(w, text)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	text := testutil.SourceArchive(t, map[string]string{
		"go.mod": "module example.com/provider\nrequire example.com/sdk v1.0.0\n",
		"enum/enum.go": `package enum
import "github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
type valueser[T any] interface { ~string; Values() []T }
func Values[T valueser[T]]() []string { var t T; return nil }
func Validate[T valueser[T]]() schema.SchemaValidateFunc { return validation.StringInSlice(Values[T](), false) }
`,
		"provider.go": `package provider
import "github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
func provider() *schema.Provider { return &schema.Provider{Schema: map[string]*schema.Schema{
	"region": {Type: schema.TypeString, Optional: true, ConflictsWith: []string{"label"}},
	"label": {Type: schema.TypeString, Optional: true, ValidateFunc: unknown},
}} }
`,
		"item.go": `package provider
import ("example.com/provider/enum"; "example.com/sdk/types")
var items = map[string]*schema.Resource{"sample_item": item()}
func item() *schema.Resource { return &schema.Resource{Schema: map[string]*schema.Schema{
	"name": {Type: schema.TypeString, Optional: true, ForceNew: true, Default: "x"},
	"mode": {Type: schema.TypeString, Optional: true, ValidateFunc: enum.Validate[types.Mode]()},
}} }
`}).Bytes()
	release := `{"source": "https://github.com/test/terraform-provider-sample", "tag": "v1.0.0"}`
	var asked []string
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = transport(func(r *http.Request) *http.Response {
		w := httptest.NewRecorder()
		if url := r.URL.String(); len(asked) == 0 || asked[len(asked)-1] != url {
			asked = append(asked, url)
		}
		switch r.URL.Host {
		case publicRegistry:
			io.WriteString(w, release)
		case "codeload.github.com":
			w.Write(text)
		case "proxy.golang.org":
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(module.Bytes()))
		default:
			t.Error("unexpected host", r.URL.Host)
		}
		return w.Result()
	})
	root := t.TempDir()
	lockFile(t, root, address, "1.0.0")
	read := func() (string, source.Facts) {
		t.Helper()
		var log strings.Builder
		if err := ReadProviderSources(t.Context(), root, "", &log); err != nil {
			t.Fatal(err)
		}
		return log.String(), LockedSourceFacts(t.Context(), root).Types[ResourceKey(address, "sample_item")]
	}
	for _, bad := range []string{"{", `{"source": "https://gitlab.com/a/b", "tag": "v1"}`, `{"source": "https://github.com/a/..", "tag": "v1"}`, `{"source": "https://github.com/a/b", "tag": "../v1"}`} {
		good := release
		release = bad
		if log, _ := read(); !strings.HasPrefix(log, "Provider source unavailable: ") || len(asked) != 1 {
			t.Error(bad, log, asked)
		}
		release, asked = good, nil
	}
	log, facts := read()
	if log != "Read provider source: "+address+" 1.0.0, 1 resource types\n" {
		t.Error(log)
	}
	if want := []string{
		"https://registry.terraform.io/v1/providers/test/sample/1.0.0",
		"https://codeload.github.com/test/terraform-provider-sample/tar.gz/refs/tags/v1.0.0",
		"https://proxy.golang.org/example.com/sdk/@v/v1.0.0.zip",
	}; !reflect.DeepEqual(asked, want) {
		t.Error(asked)
	}
	if !reflect.DeepEqual(facts.Replace, []string{"name"}) || facts.Defaults["name"] != `"x"` ||
		len(facts.Limits["mode"]) != 1 || !reflect.DeepEqual(facts.Limits["mode"][0].Values, []string{"fast", "slow"}) {
		t.Errorf("%+v", facts)
	}
	providerFacts := LockedSourceFacts(t.Context(), root).Types[ConfigurationKey(address)]
	if !providerFacts.Config || !reflect.DeepEqual(providerFacts.Unread, []string{"label"}) ||
		!reflect.DeepEqual(providerFacts.Limits["region"], []source.Limit{{Kind: "conflicts_with", Fields: []string{"label"}}}) {
		t.Errorf("configuration facts not cached: %+v", providerFacts)
	}
	asked = nil
	if log, _ := read(); !strings.HasPrefix(log, "Provider source already read: ") || asked != nil {
		t.Error(log, asked)
	}
}
