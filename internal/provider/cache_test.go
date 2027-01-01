package provider

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/zclconf/go-cty/cty"
)

const (
	cacheTestAddress = "registry.example/test/sample"
	cacheTestHash    = "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	cacheOtherHash   = "h1://////////////////////////////////////////8="
)

func TestSchemaCacheLookup(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TFCK_CACHE_DIR", filepath.Join(t.TempDir(), "schemas"))
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	const resource = "sample_item"
	s := tfjson.Schema{Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"name": {AttributeType: cty.String, Required: true},
		"secret": {AttributeNestedType: &tfjson.SchemaNestedAttributeType{
			NestingMode: "single", Attributes: map[string]*tfjson.SchemaAttribute{
				"value": {AttributeType: cty.String, WriteOnly: true},
			},
		}},
	}}}
	group := map[string]tfjson.Schema{resource: s}
	s.Identity = &tfjson.SchemaNestedAttributeType{NestingMode: "single", Attributes: map[string]*tfjson.SchemaAttribute{
		"id": {AttributeType: cty.String, Required: true}, "region": {AttributeType: cty.String, Optional: true},
	}}
	schema := &typ.GetProviderSchemaResponse{
		ResourceTypes: map[string]tfjson.Schema{resource: s}, DataSources: group, EphemeralResourceTypes: group, Actions: group,
		Provider: tfjson.Schema{Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"region": {AttributeType: cty.String, Required: true}}}},
		Functions: map[string]typ.FunctionDecl{"label": {
			Parameters:        []typ.FunctionParam{{Name: "value", Type: cty.String}},
			VariadicParameter: &typ.FunctionParam{Name: "suffix", Type: cty.Number, AllowNullValue: true},
			ReturnType:        cty.Object(map[string]cty.Type{"value": cty.String}),
		}},
	}
	if err := writeSchemaCache(t.Context(), id, schema); err != nil {
		t.Fatal(err)
	}
	path := id.path(schemaCacheDir())
	for path, want := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700, os.Getenv("TFCK_CACHE_DIR"): 0700} {
		info, err := os.Stat(path)
		if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != want {
			t.Fatalf("cache permissions: got %v, %v, want %o", info, err, want)
		}
	}
	base, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	lock := func(address, version string, hashes ...string) {
		t.Helper()
		quoted := make([]string, 0, len(hashes))
		for _, hash := range hashes {
			quoted = append(quoted, fmt.Sprintf("%q", hash))
		}
		s := fmt.Sprintf("provider %q {\nversion = %q\nhashes = [%s]\n}\n", address, version, strings.Join(quoted, ","))
		if err := os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(found bool) {
		t.Helper()
		view, close := base.WithCachedSchemas(t.Context(), root)
		defer close()
		for _, mode := range []string{"", "data.", "ephemeral.", "action."} {
			key := ResourceKey(cacheTestAddress, mode+resource)
			b := view.schema(key)
			if (b != nil) != found {
				t.Fatalf("%s cache hit = %t, want %t", mode, b != nil, found)
			}
			if b != nil && (b.rpc != nil || !b.fields["secret"].nested.fields["value"].sensitive || !b.fields["name"].required) {
				t.Fatal("cached schema lost validation or redaction metadata")
			}
		}
		config := view.schema(ConfigurationKey(cacheTestAddress))
		fn, hasFunction := view.Functions(cacheTestAddress)["label"]
		idType := view.IdentityType(ResourceKey(cacheTestAddress, resource))
		if found != (config != nil) || found != hasFunction || found != (idType != cty.NilType) {
			t.Fatal("configuration, functions and identity must follow the lockfile")
		}
		if found {
			want := cty.ObjectWithOptionalAttrs(map[string]cty.Type{"id": cty.String, "region": cty.String}, []string{"region"})
			args := []cty.Value{cty.StringVal("value"), cty.NullVal(cty.Number)}
			v, err := fn.Call(args)
			if config.rpc != nil || !config.fields["region"].required || !idType.Equals(want) || !idType.AttributeOptional("region") ||
				err != nil || v.IsKnown() || !v.Type().Equals(schema.Functions["label"].ReturnType) {
				t.Fatal("cached configuration, function or identity lost schema metadata")
			}
		}
		if view.schema(ResourceKey(cacheTestAddress, "sample_unknown")) != nil || base.schema(ResourceKey(cacheTestAddress, resource)) != nil {
			t.Fatal("cache supplied an absent or unrelated schema")
		}
	}
	check(false) // No lockfile.
	lock(id.Address, id.Version, cacheOtherHash, id.Hash, "zh:ignored")
	check(true)
	lock("registry.example/test/other", id.Version, id.Hash)
	check(false)
	lock(id.Address, "1.2.4", id.Hash)
	check(false)
	lock(id.Address, id.Version, cacheOtherHash, "zh:ignored")
	check(false)
	lock(id.Address, id.Version, "zh:"+strings.TrimPrefix(id.Hash, "h1:"))
	check(false)
	lock(id.Address, id.Version, id.Hash)

	// A valid archive at the expected filename must still match its own metadata.
	for _, wrong := range []cacheIdentity{
		{"registry.example/test/other", id.Version, id.Hash, id.Format},
		{id.Address, "1.2.4", id.Hash, id.Format},
		{id.Address, id.Version, cacheOtherHash, id.Format},
		{id.Address, id.Version, id.Hash, id.Format + 1},
	} {
		data := testCacheArchive(t, wrong, map[string]string{resource: `{"block":{}}`})
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		check(false)
	}
	data := testCacheArchive(t, id, map[string]string{resource: `{"block":{"attributes":{"bad":null}}}`})
	for _, corrupt := range [][]byte{[]byte("not a zip"), data[:len(data)/2], data} {
		if err := os.WriteFile(path, corrupt, 0600); err != nil {
			t.Fatal(err)
		}
		check(false)
	}
	var writes sync.WaitGroup
	for range 4 {
		writes.Go(func() {
			if err := writeSchemaCache(t.Context(), id, schema); err != nil {
				t.Error(err)
			}
		})
	}
	writes.Wait()
	check(true)
	view, close := base.WithCachedSchemas(t.Context(), root)
	defer close()
	if view.schema(ResourceKey(cacheTestAddress, resource)) == nil {
		t.Fatal("concurrent writers left no usable entry")
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary files leaked: %v, %v", entries, err)
	}
}

func testCacheArchive(t testing.TB, id cacheIdentity, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	if err := z.SetComment(string(mustCacheJSON(t, id))); err != nil {
		t.Fatal(err)
	}
	for name, value := range entries {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprint(w, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func mustCacheJSON(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSchemaCacheArchiveLimits(t *testing.T) {
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	if decodeSchemaArchive(nil, maxSchemaArchive+1, id) != nil {
		t.Fatal("oversized cache archive was accepted")
	}
	oversized := testCacheArchive(t, id, map[string]string{"sample_item": strings.Repeat("a", maxCachedBlock+1)})
	if decodeSchemaArchive(bytes.NewReader(oversized), int64(len(oversized)), id) != nil {
		t.Fatal("oversized compressed resource was accepted")
	}
	partial := testCacheArchive(t, id, map[string]string{"sample_valid": `{"block":{}}`, "sample_invalid": `null`, configName: `{"functions":{"broken":null}}`})
	a := decodeSchemaArchive(bytes.NewReader(partial), int64(len(partial)), id)
	if a == nil || a.block("sample_valid") == nil || a.block("sample_invalid") != nil || a.block(configName) != nil {
		t.Fatal("an invalid resource must not affect unrelated resources in the archive")
	}
}

func TestCacheRejectsUnsafeResourceJSON(t *testing.T) {
	for _, test := range []struct{ name, input string }{
		{"sample_item", `null`}, {"sample_item", `{} {}`}, {"sample_item", `{"block":{},"block":{}}`},
		{"sample_item", `{"block":{"attributes":{"bad":{"type":["list",null]}}}}`},
		{"sample_item", `{"block":{"attributes":{"bad":{"type":["object",{},["missing"]]}}}}`},
		{"sample_item", `{"block":{"attributes":{"bad":{"type":"string","nested_type":{"nesting_mode":"single"}}}}}`},
		{"sample_item", `{"block":{},"identity":{"attributes":{"id":null}}}`},
		{"sample_item", `{"block":{},"identity":{"attributes":{"id":{"type":["list",null]}}}}`},
		{configName, `{"functions":{"label":{"parameters":[null],"return_type":"string"}}}`},
		{configName, `{"functions":{"label":{"variadic_parameter":{"name":"rest"},"return_type":"string"}}}`},
		{configName, `{"functions":{"label":{"return_type":["object",{},["missing"]]}}}`},
		{configName, `{"ignored":` + strings.Repeat("[", 200) + "null" + strings.Repeat("]", 200) + `}`},
		{configName, `{"ignored":"` + strings.Repeat("a", maxCachedBlock) + `"}`},
	} {
		if b := decodeCachedEntry(test.name, []byte(test.input)); b != nil {
			t.Fatal("unsafe cached schema entry was accepted")
		}
	}
}

// Keep the provider package's single CI fuzz target while seeding both formats.
func seedSchemaCacheFuzz(f *testing.F) func(string) {
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	const config = `{"block":{"attributes":{"region":{"type":"string"}}},"functions":{"label":{"return_type":"string","parameters":[{"name":"name","type":"string"}]}}}`
	const resource = `{"block":{},"identity":{"attributes":{"id":{"type":"string","required":true}}}}`
	f.Add(string(testCacheArchive(f, id, map[string]string{configName: config, "sample_item": resource})))
	f.Add(config)
	f.Add(resource)
	f.Add(`{"block":{"attributes":{"bad":{"type":["object",{},["missing"]]}}}}`)
	return func(input string) {
		if a := decodeSchemaArchive(strings.NewReader(input), int64(len(input)), id); a != nil {
			_ = a.block("sample_item")
			_ = a.block(configName)
		}
		_ = decodeCachedEntry("sample_item", []byte(input))
		_ = decodeCachedEntry(configName, []byte(input))
	}
}

func TestCachedEntriesAreChecked(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", filepath.Join(t.TempDir(), "schemas"))
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	block := tfjson.Schema{Block: &tfjson.SchemaBlock{}}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, tc := range map[string]struct {
		ctx    context.Context
		schema *typ.GetProviderSchemaResponse
		id     cacheIdentity
	}{
		"canceled":  {canceled, &typ.GetProviderSchemaResponse{}, id},
		"type name": {t.Context(), &typ.GetProviderSchemaResponse{ResourceTypes: map[string]tfjson.Schema{"a b": block}}, id}, "large header": {t.Context(), &typ.GetProviderSchemaResponse{}, cacheIdentity{strings.Repeat("a", maxCacheIdentity), "1.2.3", cacheTestHash, schemaCacheFormat}},
	} {
		if err := writeSchemaCache(tc.ctx, tc.id, tc.schema); err != errSchemaCacheWrite {
			t.Error(name, err)
		}
	}
	if err := writeSchemaCache(t.Context(), id, &typ.GetProviderSchemaResponse{}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"x_item": true, "data.x": true, "ephemeral.x": true, "action.x": true, configName: true,
		"other.x": false, "data.": false, "data.a b": false, "a b": false, "": false, "../x": false,
	} {
		if validCachedEntry(name) != want {
			t.Error(name)
		}
		data := testCacheArchive(t, id, map[string]string{name: "{}"})
		if name != "" && (decodeSchemaArchive(bytes.NewReader(data), int64(len(data)), id) != nil) != want {
			t.Error("archive", name)
		}
	}
	empty := testCacheArchive(t, id, nil)
	for _, size := range []int64{0, -1} {
		if decodeSchemaArchive(bytes.NewReader(empty), size, id) != nil {
			t.Error(size)
		}
	}
	for _, entry := range []string{`{"block":{},"functions":{}}`, `{"block":{},"identity":{"attributes":{"a b":{"type":"string"}}}}`, `{"block":{},"identity":{"attributes":{"id":{}}}}`} {
		if b := decodeCachedEntry("x_item", []byte(entry)); b != nil {
			t.Error(entry)
		}
	}
	if decodeCachedEntry("data.x", []byte(`{"block":{},"identity":{"attributes":{}}}`)) != nil || decodeCachedEntry(configName, []byte(`{"identity":{"attributes":{}}}`)) != nil {
		t.Error("only resources have an identity")
	}
	for hash, want := range map[string]bool{cacheTestHash: true, "h2:" + cacheTestHash[3:]: false, cacheTestHash[:len(cacheTestHash)-1]: false, "h1:" + strings.Repeat("!", 44): false, "h1:" + strings.Repeat("A", 44): false} {
		if validH1(hash) != want {
			t.Error(hash)
		}
	}
}
