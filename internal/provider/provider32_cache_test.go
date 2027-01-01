package provider

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/zclconf/go-cty/cty"
)

func TestProvider32ArchiveBoundaries(t *testing.T) {
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	const entry = `{"block":{}}`
	for _, tc := range []struct {
		name string
		size int64
		want bool
	}{
		{"exact archive limit", maxSchemaArchive, true}, {"past archive limit", maxSchemaArchive + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := id.path(dir)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			data := testCacheArchive(t, id, map[string]string{"sample_item": entry})
			if _, err := f.WriteAt(data, tc.size-int64(len(data))); err != nil {
				f.Close()
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			open := openSchemaCache(dir, id)
			if open != nil {
				defer open.file.Close()
			}
			if (open != nil) != tc.want || open != nil && open.block("sample_item") == nil {
				t.Fatalf("archive of %d bytes: accepted=%t", tc.size, open != nil)
			}
			if got, ok := archiveIdentity(path); ok != tc.want || ok && got != id {
				t.Fatalf("release index accepted=%t, identity=%+v", ok, got)
			}
		})
	}

	for _, n := range []int{maxCachedTypes, maxCachedTypes + 1} {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		if err := z.SetComment(string(mustCacheJSON(t, id))); err != nil {
			t.Fatal(err)
		}
		for i := range n {
			if _, err := z.CreateRaw(&zip.FileHeader{Name: fmt.Sprintf("r%d", i)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if a := decodeSchemaArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()), id); (a != nil) != (n == maxCachedTypes) {
			t.Fatalf("archive of %d entries: accepted=%t", n, a != nil)
		}
	}
}

func TestProvider32ArchivePathAndEntryIsolation(t *testing.T) {
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	const name = "sample_item"
	const entry = `{"block":{"attributes":{"name":{"type":"string","optional":true}}}}`
	dir := t.TempDir()
	path := id.path(dir)
	target := filepath.Join(dir, "other.zip")
	if err := os.WriteFile(target, testCacheArchive(t, id, map[string]string{name: entry}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if got := openSchemaCache(dir, id); got != nil {
		got.file.Close()
		t.Fatal("an archive symlink was followed")
	}

	for _, value := range []string{"null", entry + strings.Repeat(" ", maxArchiveIndex)} {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		if err := z.SetComment(string(mustCacheJSON(t, id))); err != nil {
			t.Fatal(err)
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, value); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		a := decodeSchemaArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()), id)
		if a == nil {
			t.Fatal("valid ZIP index rejected")
		}
		if b := a.block(name); (b != nil) == (value == "null") || b != nil && !b.ty.HasAttribute("name") {
			t.Fatal("unidentified archives shared decoded entries, or entry reads hit the index budget")
		}
	}
	deep := strings.Repeat(`["list",`, 130) + `"string"` + strings.Repeat("]", 130)
	for _, input := range []string{
		`{"block":{"attributes":{"name":{"type":` + deep + `}}}}`,
		`{"block":{"attributes":{"name":{"type":["tuple",[null]]}}}}`,
		`{"block":{"attributes":{"name":{"type":["object",{"value":null}]}}}}`,
	} {
		if decodeCachedEntry(name, []byte(input)) != nil {
			t.Fatalf("unsafe cached attribute accepted: %.80s", input)
		}
	}
	padded := entry + strings.Repeat(" ", maxCachedBlock-len(entry))
	if decodeCachedEntry(name, []byte(padded)) == nil {
		t.Fatal("the entry size limit is inclusive")
	}
}

// Cancel exactly at an Err checkpoint, without racing file operations.
type provider32CancelAt struct {
	context.Context
	cancel context.CancelFunc
	left   int
}

func (c *provider32CancelAt) Err() error {
	c.left--
	if c.left == 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestProvider32AtomicCacheCancellation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TFCK_CACHE_DIR", dir)
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	id.Version += strings.Repeat("x", maxCacheIdentity-len(mustCacheJSON(t, id)))
	if err := writeSchemaCache(t.Context(), id, &typ.GetProviderSchemaResponse{}); err != nil {
		t.Fatalf("cannot write archive at the identity limit: %v", err)
	}
	path := id.path(dir)
	if got, ok := archiveIdentity(path); !ok || got != id {
		t.Fatalf("cannot read identity at its byte limit: %t", ok)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	newSchema := &typ.GetProviderSchemaResponse{ResourceTypes: map[string]tfjson.Schema{"sample_item": {Block: &tfjson.SchemaBlock{}}}}
	for _, at := range []int{2, 4} {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		gone := &provider32CancelAt{ctx, cancel, at}
		if err := writeSchemaCache(gone, id, newSchema); err != errSchemaCacheWrite {
			t.Fatalf("cancellation at checkpoint %d published a schema: %v", at, err)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
			t.Fatalf("cancellation replaced the previous archive: %v", err)
		}
	}
	longName := strings.Repeat("x", 60000)
	for i := range maxArchiveIndex/len(longName) + 1 {
		newSchema.ResourceTypes[fmt.Sprint(longName, i)] = tfjson.Schema{Block: &tfjson.SchemaBlock{}}
	}
	if err := writeSchemaCache(t.Context(), id, newSchema); err != errSchemaCacheWrite {
		t.Fatalf("writer published an archive whose index cannot be read: %v", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("invalid index replaced the previous archive: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("failed writes left files: %v %v", entries, err)
	}
}

func TestProvider32AssumedSourceFacts(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", t.TempDir())
	root := t.TempDir()
	const name = "sample_item"
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	doc := &typ.GetProviderSchemaResponse{ResourceTypes: map[string]tfjson.Schema{name: {Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"name": {AttributeType: cty.String, Optional: true},
	}}}}}
	if err := writeSchemaCache(t.Context(), id, doc); err != nil {
		t.Fatal(err)
	}
	if err := writeReplacements(lockedProvider{address: id.Address, version: id.Version}, map[string]source.Facts{
		name: {Limits: map[string][]source.Limit{"name": {{Kind: "enum", Values: []string{"allowed"}}}}},
	}, false); err != nil {
		t.Fatal(err)
	}
	r := &Registry{}
	r.WithSource(SourceFacts{})
	key := ResourceKey(id.Address, name)
	view, closeView := r.WithCachedSchemas(t.Context(), root)
	t.Cleanup(closeView)
	view.AssumeVersions(func(address, version string) bool { return address == id.Address && version == id.Version })
	if got := view.Constraints(key, "name"); len(got) != 1 || !got[0].Permits(cty.StringVal("allowed")) || got[0].Permits(cty.StringVal("other")) {
		t.Fatalf("assumed provider lost its own source constraints: %+v", got)
	}
	if b := view.WithoutAssumed().schema(key); b != nil || r.schema(key) != nil {
		t.Fatal("assumed schema spread beyond the workspace that selected it")
	}
}

func TestProvider32DisabledCache(t *testing.T) {
	t.Setenv("TFCK_CACHE_DIR", "")
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Chdir(t.TempDir())
	r := &Registry{}
	view, closeView := r.WithCachedSchemas(t.Context(), ".")
	defer closeView()
	if view != r || schemaCacheDir() != "" {
		t.Fatal("missing user cache directory should disable schema caches")
	}
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	if err := writeSchemaCache(t.Context(), id, &typ.GetProviderSchemaResponse{}); err != errSchemaCacheWrite {
		t.Fatalf("schema write with no cache directory: %v", err)
	}
	if err := writeReplacements(lockedProvider{address: id.Address, version: id.Version}, nil, false); err != errSchemaCacheWrite {
		t.Fatalf("source write with no cache directory: %v", err)
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 0 {
		t.Fatalf("cache written to the current directory: %v, %v", files, err)
	}
}

func TestProvider32CacheVersionIndexMetadata(t *testing.T) {
	dir := t.TempDir()
	for i, invalid := range []func(string) string{
		func(s string) string { return strings.TrimSuffix(s, "}") + `,"unexpected":true}` },
		func(s string) string { return s + strings.Repeat(" ", maxCacheIdentity) },
	} {
		id := cacheIdentity{cacheTestAddress, fmt.Sprintf("1.2.%d", i), cacheTestHash, schemaCacheFormat}
		var data bytes.Buffer
		z := zip.NewWriter(&data)
		if err := z.SetComment(invalid(string(mustCacheJSON(t, id)))); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		path := id.path(dir)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		if got, ok := archiveIdentity(path); ok {
			t.Fatalf("indexed invalid cache metadata: %+v", got)
		}
	}
	if found := availableSchemas(dir); len(found) != 0 {
		t.Fatalf("invalid archive offered as an available provider: %v", found)
	}
}

func TestProvider32CachedOnlyWhileActive(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TFCK_CACHE_DIR", dir)
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	if err := writeSchemaCache(t.Context(), id, &typ.GetProviderSchemaResponse{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	view, closeView := (&Registry{}).WithCachedSchemas(ctx, t.TempDir())
	t.Cleanup(closeView)
	view.AssumeVersions(func(string, string) bool { return true })
	key := ConfigurationKey(id.Address)
	if view.schema(key) == nil {
		t.Fatal("active view missed cached provider configuration")
	}
	cancel()
	if view.schema(key) != nil {
		t.Fatal("canceled workspace reused a previously opened schema")
	}
}
