package provider

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/zclconf/go-cty/cty"
)

func TestCacheArchiveMetadata(t *testing.T) {
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	for _, name := range []string{"largest entry", "oversized entry", "duplicate", "symlink", "impossible compressed size", "exact comment", "oversized comment"} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			z := zip.NewWriter(&buf)
			metadata := string(mustCacheJSON(t, id))
			want := name == "largest entry" || name == "exact comment"
			h := zip.FileHeader{Name: "sample_item", Method: zip.Store}
			switch name {
			case "largest entry":
				h.UncompressedSize64 = maxCachedBlock
			case "oversized entry":
				h.UncompressedSize64 = maxCachedBlock + 1
			case "duplicate":
				if _, err := z.Create(h.Name); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				h.SetMode(os.ModeSymlink | 0600)
			case "impossible compressed size":
				h.CompressedSize64 = maxSchemaArchive
			case "exact comment", "oversized comment":
				n := maxCacheIdentity
				if name == "oversized comment" {
					n++
				}
				metadata += strings.Repeat(" ", n-len(metadata))
			}
			if err := z.SetComment(metadata); err != nil {
				t.Fatal(err)
			}
			if _, err := z.CreateRaw(&h); err != nil {
				t.Fatal(err)
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			a := decodeSchemaArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()), id)
			if (a != nil) != want {
				t.Fatalf("cache accepted=%t, want %t", a != nil, want)
			}
		})
	}
	if got := decodeSchemaArchive(nil, 0, id); got != nil {
		t.Fatal("empty cache accepted")
	}
}

func TestCacheWriteIsAtomicAndViewClosesArchive(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	t.Setenv("TFCK_CACHE_DIR", dir)
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	good := &typ.GetProviderSchemaResponse{ResourceTypes: map[string]tfjson.Schema{"sample_item": {Block: &tfjson.SchemaBlock{}}}}
	if err := writeSchemaCache(t.Context(), id, good); err != nil {
		t.Fatal(err)
	}
	file := id.path(dir)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	badSchema := func(name string, b *tfjson.SchemaBlock) *typ.GetProviderSchemaResponse {
		return &typ.GetProviderSchemaResponse{ResourceTypes: map[string]tfjson.Schema{name: {Block: b}}}
	}
	badFunction := &typ.GetProviderSchemaResponse{Functions: map[string]typ.FunctionDecl{"broken": {ReturnType: cty.Capsule("opaque", reflect.TypeFor[int]())}}}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		id   cacheIdentity
		doc  *typ.GetProviderSchemaResponse
	}{
		{"canceled", canceled, id, good},
		{"invalid entry name", t.Context(), id, badSchema("bad/path", &tfjson.SchemaBlock{})},
		{"unserializable return type", t.Context(), id, badFunction},
		{"oversized identity", t.Context(), cacheIdentity{id.Address, strings.Repeat("a", maxCacheIdentity), id.Hash, id.Format}, good},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := writeSchemaCache(tc.ctx, tc.id, tc.doc); !errors.Is(err, errSchemaCacheWrite) {
				t.Fatalf("write: %v", err)
			}
			got, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(got, before) {
				t.Fatalf("failed write replaced the prior cache: %v", err)
			}
			entries, err := os.ReadDir(filepath.Dir(file))
			if err != nil || len(entries) != 1 {
				t.Fatalf("failed write left files: %v, %v", entries, err)
			}
		})
	}
	lock := fmt.Sprintf("provider %q {\nversion = %q\nhashes = [%q, %q]\n}\n", id.Address, id.Version, id.Hash, cacheOtherHash)
	if err := os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte(lock), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	view, closeView := r.WithCachedSchemas(t.Context(), root)
	t.Cleanup(closeView)
	if b := view.schema(ResourceKey(id.Address, "sample_item")); b == nil {
		t.Fatal("lookup ignored the first valid package hash")
	}
	a := view.cached.archive(id.Address)
	if a == nil || a.file == nil {
		t.Fatal("no open cache archive")
	}
	closeView()
	if _, err := a.file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("archive was not closed: %v", err)
	}
	stale, staleClose := r.WithCachedSchemas(canceled, root)
	defer staleClose()
	if b := stale.schema(ResourceKey(id.Address, "sample_item")); b != nil {
		t.Fatal("canceled analysis used a cache entry")
	}
}

func TestCachedTypeNamesAndMissingTypes(t *testing.T) {
	dir, root := t.TempDir(), t.TempDir()
	t.Setenv("TFCK_CACHE_DIR", dir)
	const other = "registry.example/test/other"
	for _, tc := range []struct{ address, name string }{{cacheTestAddress, "sample_item"}, {other, "other_item"}} {
		id := cacheIdentity{tc.address, "1.2.3", cacheTestHash, schemaCacheFormat}
		entry := tfjson.Schema{Block: &tfjson.SchemaBlock{}}
		if err := writeSchemaCache(t.Context(), id, &typ.GetProviderSchemaResponse{
			ResourceTypes: map[string]tfjson.Schema{tc.name: entry},
			DataSources:   map[string]tfjson.Schema{tc.name: entry},
		}); err != nil {
			t.Fatal(err)
		}
	}
	lock := fmt.Sprintf("provider %q {\nversion = \"1.2.3\"\nhashes = [%q]\n}\n", cacheTestAddress, cacheTestHash)
	if err := os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte(lock), 0600); err != nil {
		t.Fatal(err)
	}
	r := &Registry{}
	// A registry view never takes ownership of live connections.
	live := &Registry{clients: []*connection{nil}}
	if got, done := live.WithCachedSchemas(t.Context(), root); got != live || got.cached != nil {
		done()
		t.Fatal("attached registry attempted to open a cache view")
	} else {
		done()
	}
	var absent *Registry
	if got, done := absent.WithCachedSchemas(t.Context(), root); got != nil {
		done()
		t.Fatal("nil registry yielded a cache view")
	} else {
		done()
	}
	if got := absent.AssumedVersions(); got != nil {
		t.Fatal("nil registry has assumed versions")
	}
	view, done := r.WithCachedSchemas(t.Context(), root)
	defer done()
	for _, mode := range []string{"", "data"} {
		if got := view.TypeNames(mode); !slices.Equal(got, []string{"sample_item"}) {
			t.Fatalf("locked %q names: %v", mode, got)
		}
	}
	key := ResourceKey(cacheTestAddress, "data.sample_itm")
	if details, missing := view.MissingType(key); !missing || details.Suggestion != "sample_item" {
		t.Fatalf("missing cached type: %+v, %t", details, missing)
	}
	if details, missing := view.MissingType(ResourceKey(other, "other_itm")); missing || details.Suggestion != "" {
		t.Fatalf("unselected schema is not evidence of a missing type: %+v, %t", details, missing)
	}
	view.AssumeVersions(func(address, version string) bool { return address == other && version == "1.2.3" })
	if got := view.TypeNames(""); !slices.Equal(got, []string{"other_item", "sample_item"}) {
		t.Fatalf("assumed names: %v", got)
	}
	if got := view.WithoutAssumed().TypeNames(""); !slices.Equal(got, []string{"sample_item"}) {
		t.Fatalf("without assumed names: %v", got)
	}
}

func TestCacheIndexReadBudget(t *testing.T) {
	data := make([]byte, maxArchiveIndex+1)
	r := &schemaArchiveReader{ReaderAt: bytes.NewReader(data)}
	p := data[:maxArchiveIndex/2]
	for range 2 {
		if n, err := r.ReadAt(p, 0); err != nil || n != len(p) {
			t.Fatalf("within index budget: %d, %v", n, err)
		}
	}
	if n, err := r.ReadAt(p[:1], 0); err != invalidSchema || n != 0 {
		t.Fatalf("beyond index budget: %d, %v", n, err)
	}
	r.indexed = true
	if n, err := r.ReadAt(p[:1], 0); err != nil || n != 1 {
		t.Fatalf("entry read should not use the index budget: %d, %v", n, err)
	}
}

func TestCachedReleaseIndexRejectsUnusableFiles(t *testing.T) {
	dir := t.TempDir()
	id := cacheIdentity{cacheTestAddress, "1.2.3", cacheTestHash, schemaCacheFormat}
	for _, tc := range []struct {
		id   cacheIdentity
		name string
		data []byte
	}{
		{id, id.path(dir), testCacheArchive(t, id, nil)},
		{id, filepath.Join(filepath.Dir(id.path(dir)), "wrong.zip"), testCacheArchive(t, id, nil)},
		{cacheIdentity{id.Address, "bad", id.Hash, id.Format}, "", nil},
		{cacheIdentity{id.Address, "2.0.0-pre", id.Hash, id.Format}, "", nil},
		{cacheIdentity{id.Address, "3.0.0", id.Hash, id.Format + 1}, filepath.Join(filepath.Dir(id.path(dir)), "wrong-format.zip"), nil},
		{id, filepath.Join(filepath.Dir(id.path(dir)), "broken.zip"), []byte("broken")},
	} {
		name, data := tc.name, tc.data
		if name == "" {
			name = tc.id.path(dir)
		}
		if data == nil {
			data = testCacheArchive(t, tc.id, nil)
		}
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := availableSchemas(dir); len(got) != 1 || len(got[id.Address]) != 1 || got[id.Address][0] != id {
		t.Fatalf("release index: %+v", got)
	}
	for _, hash := range []string{"h1:", cacheTestHash + "\n", "h1:" + strings.Repeat("!", 43) + "="} {
		if validH1(hash) {
			t.Errorf("invalid lockfile hash %q accepted", hash)
		}
	}
}
