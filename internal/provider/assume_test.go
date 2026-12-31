package provider

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/zclconf/go-cty/cty"
)

// CacheTestSchema caches the schema of one resource type, and returns the hash
// that a lockfile needs.
func CacheTestSchema(t *testing.T, address, version, resource, attribute string) string {
	hash := "h1:" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat(version+address, 32)[:32]))
	schema := &typ.GetProviderSchemaResponse{Provider: tfjson.Schema{Block: &tfjson.SchemaBlock{}},
		ResourceTypes: map[string]tfjson.Schema{resource: {Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
			attribute: {AttributeType: cty.String, Optional: true}}}}}}
	if err := writeSchemaCache(t.Context(), cacheIdentity{address, version, hash, schemaCacheFormat}, schema); err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestAssumeVersions(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", t.TempDir())
	const address = "registry.terraform.io/hashicorp/sample"
	for _, version := range []string{"1.9.0", "1.10.0", "2.0.0", "3.0.0-beta1"} {
		CacheTestSchema(t, address, version, "sample_item", "v"+strings.ReplaceAll(version, ".", "_"))
	}
	for _, tc := range []struct {
		permits func(string) bool
		want    string
	}{
		{func(string) bool { return true }, "2.0.0"},
		{func(v string) bool { return strings.HasPrefix(v, "1.") }, "1.10.0"},
		{func(string) bool { return false }, ""},
		{nil, ""},
	} {
		reg, err := Load("", "")
		if err != nil {
			t.Fatal(err)
		}
		view, done := reg.WithCachedSchemas(t.Context(), t.TempDir())
		if tc.permits != nil {
			view.AssumeVersions(func(a, v string) bool { return a == address && tc.permits(v) })
		}
		ty := view.Type(ResourceKey(address, "sample_item"))
		if tc.want == "" && ty.IsObjectType() || tc.want != "" && (!ty.IsObjectType() || !ty.HasAttribute("v"+strings.ReplaceAll(tc.want, ".", "_"))) {
			t.Errorf("%q: %#v", tc.want, ty)
		}
		if got := view.AssumedVersions()[address]; got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
		done()
	}
	// A broken lockfile is no reason to guess.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte("provider {"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, _ := Load("", "")
	view, done := reg.WithCachedSchemas(t.Context(), root)
	defer done()
	view.AssumeVersions(func(string, string) bool { return true })
	if view.Type(ResourceKey(address, "sample_item")).IsObjectType() {
		t.Error("used a schema next to a broken lockfile")
	}
}
