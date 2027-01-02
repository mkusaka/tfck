package provider

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	tfjson "github.com/hashicorp/terraform-json"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/zclconf/go-cty/cty"
)

const (
	maxSchemaArchive = 32 << 20
	maxArchiveIndex  = 2 << 20
	maxCachedBlock   = 16 << 20 // datadog_dashboard alone has several megabytes.
	maxCachedTypes   = 16_000
	maxCacheIdentity = 4 << 10
)

var errSchemaCacheWrite = errors.New("cannot write schema cache")

type cacheIdentity struct {
	Address, Version, Hash string
	Format                 int
}

func (id cacheIdentity) path(dir string) string {
	data, _ := json.Marshal(id)
	return filepath.Join(dir, fmt.Sprintf("format-%d", id.Format), fmt.Sprintf("%x.zip", sha256.Sum256(data)))
}

func schemaCacheDir() string {
	if dir := os.Getenv("TFCK_CACHE_DIR"); dir != "" {
		return dir
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "tfck", "schemas")
}

type schemaEntry struct {
	Block     *tfjson.SchemaBlock                  `json:"block,omitempty"`
	Identity  *tfjson.SchemaNestedAttributeType    `json:"identity,omitempty"`
	Functions map[string]*tfjson.FunctionSignature `json:"functions,omitempty"`
}

// Live and cached schemas compile from the same entries. Only the live
// registry attaches a validator to the resulting block.
func schemaEntries(schema *typ.GetProviderSchemaResponse) iter.Seq2[string, schemaEntry] {
	return func(yield func(string, schemaEntry) bool) {
		config := schemaEntry{Block: schema.Provider.Block, Functions: make(map[string]*tfjson.FunctionSignature, len(schema.Functions))}
		param := func(p typ.FunctionParam) *tfjson.FunctionParameter {
			return &tfjson.FunctionParameter{Name: p.Name, Type: p.Type, IsNullable: p.AllowNullValue}
		}
		for name, fn := range schema.Functions {
			sig := &tfjson.FunctionSignature{ReturnType: fn.ReturnType}
			for _, p := range fn.Parameters {
				sig.Parameters = append(sig.Parameters, param(p))
			}
			if fn.VariadicParameter != nil {
				sig.VariadicParameter = param(*fn.VariadicParameter)
			}
			config.Functions[name] = sig
		}
		if !yield(configName, config) {
			return
		}
		for prefix, group := range map[string]map[string]tfjson.Schema{"": schema.ResourceTypes, "data.": schema.DataSources, "ephemeral.": schema.EphemeralResourceTypes, "action.": schema.Actions} {
			for name, s := range group {
				if !yield(prefix+name, schemaEntry{Block: s.Block, Identity: s.Identity}) {
					return
				}
			}
		}
	}
}

func (e *schemaEntry) compile(name string) (*block, error) {
	if e == nil {
		return nil, invalidSchema
	}
	if name == configName {
		if e.Identity != nil {
			return nil, invalidSchema
		}
		return compileConfig(e.Block, e.Functions)
	}
	if e.Functions != nil || e.Identity != nil && strings.Contains(name, ".") {
		return nil, invalidSchema
	}
	b, err := compile(e.Block)
	if err != nil || e.Identity == nil {
		return b, err
	}
	fields := make(map[string]cty.Type, len(e.Identity.Attributes))
	var optional []string
	for name, attr := range e.Identity.Attributes {
		if attr == nil || attr.AttributeType == cty.NilType || !hclsyntax.ValidIdentifier(name) {
			return nil, invalidSchema
		}
		fields[name] = attr.AttributeType
		if !attr.Required {
			optional = append(optional, name)
		}
	}
	b.identity = cty.ObjectWithOptionalAttrs(fields, optional)
	return b, nil
}

func writeSchemaCache(ctx context.Context, id cacheIdentity, schema *typ.GetProviderSchemaResponse) error {
	dir := schemaCacheDir()
	if dir == "" || ctx.Err() != nil {
		return errSchemaCacheWrite
	}
	path := id.path(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return errSchemaCacheWrite
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".schema-*")
	if err != nil {
		return errSchemaCacheWrite
	}
	defer os.Remove(f.Name())
	defer f.Close()
	z := zip.NewWriter(f)
	metadata, _ := json.Marshal(id)
	if len(metadata) > maxCacheIdentity || z.SetComment(string(metadata)) != nil {
		return errSchemaCacheWrite
	}
	n := 0
	for name, entry := range schemaEntries(schema) {
		n++
		if ctx.Err() != nil || n > maxCachedTypes || !validCachedEntry(name) {
			return errSchemaCacheWrite
		}
		data, err := json.Marshal(entry)
		if err != nil || len(data) > maxCachedBlock {
			return errSchemaCacheWrite
		}
		w, err := z.Create(name)
		if err != nil {
			return errSchemaCacheWrite
		}
		if _, err := w.Write(data); err != nil {
			return errSchemaCacheWrite
		}
	}
	if z.Close() != nil {
		return errSchemaCacheWrite
	}
	info, err := f.Stat()
	if err != nil || decodeSchemaArchive(f, info.Size(), id) == nil || f.Close() != nil || ctx.Err() != nil || os.Rename(f.Name(), path) != nil {
		return errSchemaCacheWrite
	}
	return nil
}

type providerSchemaCache struct {
	file  *os.File
	types map[string]*zip.File
	id    archiveVersion
}

// archiveVersion tells versions of a file apart, as long as it is replaced and
// not edited.
type archiveVersion struct {
	path     string
	size     int64
	modified time.Time
}

type decodedType struct {
	archive archiveVersion
	name    string
}

// decodedBlocks keeps the types that some root asked for. Roots of one
// repository use the same ones, and compiling a large type takes milliseconds.
var decodedBlocks sync.Map // decodedType: *block

func openSchemaCache(dir string, id cacheIdentity) *providerSchemaCache {
	path := id.path(dir)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSchemaArchive {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
		if archive := decodeSchemaArchive(f, info.Size(), id); archive != nil {
			archive.file, archive.id = f, archiveVersion{path, info.Size(), info.ModTime()}
			return archive
		}
	}
	f.Close()
	return nil
}

// Bound ZIP index reads before archive/zip can allocate entries for them.
// Once the directory is validated, individual entry reads have their own limits.
type schemaArchiveReader struct {
	io.ReaderAt
	indexBytes int
	indexed    bool
}

func (r *schemaArchiveReader) ReadAt(p []byte, off int64) (int, error) {
	if !r.indexed {
		if len(p) > maxArchiveIndex-r.indexBytes {
			return 0, invalidSchema
		}
		r.indexBytes += len(p)
	}
	return r.ReaderAt.ReadAt(p, off)
}

func decodeSchemaArchive(r io.ReaderAt, size int64, want cacheIdentity) *providerSchemaCache {
	if size <= 0 || size > maxSchemaArchive {
		return nil
	}
	reader := &schemaArchiveReader{ReaderAt: r}
	z, err := zip.NewReader(reader, size)
	if err != nil || len(z.Comment) > maxCacheIdentity || len(z.File) > maxCachedTypes {
		return nil
	}
	var got cacheIdentity
	if jsonv2.Unmarshal([]byte(z.Comment), &got, jsonv2.RejectUnknownMembers(true)) != nil ||
		!cacheEntryMatches(want.Address, want.Version, want.Hash, got.Address, got.Version, got.Hash, got.Format) {
		return nil
	}
	archive := &providerSchemaCache{types: make(map[string]*zip.File, len(z.File))}
	for _, f := range z.File {
		if !validCachedEntry(f.Name) || archive.types[f.Name] != nil || !f.Mode().IsRegular() ||
			f.UncompressedSize64 > maxCachedBlock || f.CompressedSize64 > uint64(size) {
			return nil
		}
		archive.types[f.Name] = f
	}
	reader.indexed = true
	return archive
}

func validCachedEntry(name string) bool {
	if name == configName {
		return true
	}
	if mode, kind, ok := strings.Cut(name, "."); ok {
		return (mode == "data" || mode == "ephemeral" || mode == "action") && hclsyntax.ValidIdentifier(kind)
	}
	return hclsyntax.ValidIdentifier(name)
}

func (a *providerSchemaCache) block(name string) *block {
	f := a.types[name]
	if f == nil {
		return nil
	}
	key := decodedType{a.id, name}
	if b, ok := decodedBlocks.Load(key); ok && a.id.path != "" {
		return b.(*block)
	}
	b := readCachedEntry(f, name)
	if b != nil && a.id.path != "" {
		decodedBlocks.Store(key, b)
	}
	return b
}

func readCachedEntry(f *zip.File, name string) *block {
	r, err := f.Open()
	if err != nil {
		return nil
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxCachedBlock+1))
	if err != nil {
		return nil
	}
	return decodeCachedEntry(name, data)
}

func decodeCachedEntry(name string, data []byte) (b *block) {
	if len(data) > maxCachedBlock {
		return nil
	}
	// cty's JSON type decoder can panic on inconsistent optional attributes.
	defer func() {
		if recover() != nil {
			b = nil
		}
	}()
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		_, err := dec.ReadToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || dec.StackDepth() > 128 {
			return nil
		}
	}
	var raw *schemaEntry
	ty := jsonv2.UnmarshalFunc(func(data []byte, t *cty.Type) error {
		if decodeType(data, t) != nil || !validCachedType(*t) {
			return invalidSchema
		}
		return nil
	})
	if jsonv2.Unmarshal(data, &raw, jsonv2.WithUnmarshalers(ty), jsonv2.RejectUnknownMembers(true)) != nil {
		return nil
	}
	b, _ = raw.compile(name)
	return b
}

func validCachedType(t cty.Type) bool {
	switch {
	case t == cty.NilType:
		return false
	case t.IsCollectionType():
		return validCachedType(t.ElementType())
	case t.IsObjectType():
		for _, child := range t.AttributeTypes() {
			if !validCachedType(child) {
				return false
			}
		}
	case t.IsTupleType():
		for _, child := range t.TupleElementTypes() {
			if !validCachedType(child) {
				return false
			}
		}
	}
	return true
}

type cachedProvider struct {
	lockedProvider
	archive *providerSchemaCache
	looked  bool
}

type schemaCache struct {
	mu        sync.Mutex // Cases of one module are analyzed concurrently.
	dir       string
	ctx       context.Context
	providers map[string]*cachedProvider
	blocks    map[string]*block
	// Of a provider that the lockfile does not list, the newest cached version
	// is used that permits accepts.
	available map[string][]cacheIdentity
	permits   func(address, version string) bool
	assumed   map[string]string // Versions chosen like this.
}

// WithCachedSchemas returns a registry view for one static pass. Close the
// view when finished. Only requested resource types are decoded.
func (r *Registry) WithCachedSchemas(ctx context.Context, root string) (*Registry, func()) {
	dir := schemaCacheDir()
	if r == nil || len(r.clients) != 0 || dir == "" {
		return r, func() {}
	}
	locked, _, err := readLockedProviders(ctx, root)
	if _, missing := os.Lstat(filepath.Join(root, ".terraform.lock.hcl")); err != nil && !errors.Is(missing, os.ErrNotExist) {
		return r, func() {}
	}
	cache := &schemaCache{dir: dir, ctx: ctx, providers: make(map[string]*cachedProvider), blocks: make(map[string]*block)}
	for _, p := range locked {
		cache.providers[p.address] = &cachedProvider{lockedProvider: p}
	}
	view := *r
	view.cached = cache
	return &view, func() {
		for _, p := range cache.providers {
			if p.archive != nil {
				p.archive.file.Close()
			}
		}
	}
}

func (c *schemaCache) lookup(key, address, name string) *block {
	if c == nil || c.ctx.Err() != nil {
		return nil
	}
	archive := c.archive(address)
	if archive == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	b, known := c.blocks[key]
	if !known {
		b = archive.block(name)
		c.blocks[key] = b
	}
	return b
}

func (c *schemaCache) archive(address string) *providerSchemaCache {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.providers[address]
	if p == nil {
		if p = c.assume(address); p == nil {
			return nil
		}
		c.providers[address] = p
	}
	if !p.looked {
		p.looked = true
		for _, hash := range p.hashes {
			if c.ctx.Err() != nil {
				return nil
			}
			if !validH1(hash) {
				continue
			}
			p.archive = openSchemaCache(c.dir, cacheIdentity{p.address, p.version, hash, schemaCacheFormat})
			if p.archive != nil {
				break
			}
		}
	}
	return p.archive
}

// assume picks a version for a provider without a lockfile entry.
func (c *schemaCache) assume(address string) *cachedProvider {
	if c.permits == nil {
		return nil // Nobody has read the version constraints.
	}
	if c.available == nil {
		c.available = availableSchemas(c.dir)
	}
	for _, id := range c.available[address] {
		if c.permits(address, id.Version) {
			if c.assumed == nil {
				c.assumed = map[string]string{}
			}
			c.assumed[address] = id.Version
			return &cachedProvider{lockedProvider: lockedProvider{address, id.Version, []string{id.Hash}}}
		}
	}
	return &cachedProvider{looked: true}
}

// availableSchemas lists the cached releases, the newest first.
func availableSchemas(dir string) map[string][]cacheIdentity {
	out := map[string][]cacheIdentity{}
	paths, _ := filepath.Glob(filepath.Join(dir, fmt.Sprintf("format-%d", schemaCacheFormat), "*.zip"))
	versions := map[string]*version.Version{}
	for _, path := range paths {
		id, ok := archiveIdentity(path)
		if !ok || id.Format != schemaCacheFormat || id.path(dir) != path {
			continue
		}
		v, err := version.NewVersion(id.Version)
		if err != nil || v.Prerelease() != "" {
			continue
		}
		versions[id.Version] = v
		out[id.Address] = append(out[id.Address], id)
	}
	for _, ids := range out {
		slices.SortFunc(ids, func(a, b cacheIdentity) int { return versions[b.Version].Compare(versions[a.Version]) })
	}
	return out
}

func archiveIdentity(path string) (id cacheIdentity, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return id, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSchemaArchive {
		return id, false
	}
	z, err := zip.NewReader(&schemaArchiveReader{ReaderAt: f}, info.Size())
	if err != nil || len(z.Comment) > maxCacheIdentity {
		return id, false
	}
	return id, jsonv2.Unmarshal([]byte(z.Comment), &id, jsonv2.RejectUnknownMembers(true)) == nil
}

// AssumeVersions lets the registry use cached schemas of providers that the
// lockfile does not list, in the newest version that permits accepts.
func (r *Registry) AssumeVersions(permits func(address, version string) bool) {
	if r.cached == nil {
		return
	}
	r.cached.mu.Lock()
	defer r.cached.mu.Unlock()
	if r.cached.permits == nil {
		r.cached.permits = permits
	}
}

// AssumedVersions returns the versions in use that no lockfile selects.
func (r *Registry) AssumedVersions() map[string]string {
	if r == nil || r.cached == nil {
		return nil
	}
	r.cached.mu.Lock()
	defer r.cached.mu.Unlock()
	return maps.Clone(r.cached.assumed)
}

// WithoutAssumed returns a view that knows only the providers in the lockfile.
func (r *Registry) WithoutAssumed() *Registry {
	r.cached.mu.Lock()
	defer r.cached.mu.Unlock()
	view, known := *r, maps.Clone(r.cached.providers)
	for address := range r.cached.assumed {
		delete(known, address)
	}
	view.cached = &schemaCache{dir: r.cached.dir, ctx: r.cached.ctx, providers: known, blocks: map[string]*block{}}
	return &view
}

func validH1(hash string) bool {
	const prefix = "h1:"
	if len(hash) != len(prefix)+base64.StdEncoding.EncodedLen(sha256.Size) || !strings.HasPrefix(hash, prefix) {
		return false
	}
	data, err := base64.StdEncoding.Strict().DecodeString(hash[len(prefix):])
	return err == nil && len(data) == sha256.Size
}
