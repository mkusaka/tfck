package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hcldec"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	tfaddr "github.com/hashicorp/terraform-registry-address"
	"github.com/zclconf/go-cty/cty"
	"golang.org/x/mod/sumdb/dirhash"
)

const initProvider = "; run terraform init or pass --provider-bin"

type discoveryReason string

func (r discoveryReason) Error() string { return string(r) }

const (
	unreadableLock    discoveryReason = "Cannot read provider lockfile" + initProvider
	invalidLock       discoveryReason = "Invalid provider lockfile" + initProvider
	unreadablePackage discoveryReason = "cannot verify installed package" + initProvider
)

type discoveryWarning struct {
	address string
	reason  discoveryReason
}

func (w discoveryWarning) Error() string { return DiscoveryMessage(w) }

// DiscoveryMessage renders only verified provider addresses and fixed reasons.
// Do not send arbitrary underlying errors to editor clients.
func DiscoveryMessage(err error) string {
	switch e := err.(type) {
	case discoveryWarning:
		return fmt.Sprintf("Provider %s: %s", e.address, string(e.reason))
	case discoveryReason:
		return string(e)
	default:
		return "Provider discovery failed"
	}
}

// AttachDiscovered starts verified providers from an initialized root. A bad
// lockfile prevents discovery; individual package failures leave other providers
// available. Returned messages never include filesystem paths.
func (r *Registry) AttachDiscovered(ctx context.Context, root string) (warnings []error, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	const lock = ".terraform.lock.hcl"
	lockPath := filepath.Join(root, lock)
	info, err := os.Lstat(lockPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, unreadableLock
	}
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return nil, unreadableLock
	}
	file, ds := hclsyntax.ParseConfig(data, lock, hcl.InitialPos)
	if ds.HasErrors() {
		return nil, invalidLock
	}
	dataDir := os.Getenv("TF_DATA_DIR")
	if dataDir == "" {
		dataDir = ".terraform"
	}
	if !filepath.IsAbs(dataDir) {
		dataDir = filepath.Join(root, dataDir)
	}
	var binaries, addresses []string
	seen := make(map[string]bool)
	for _, b := range file.Body.(*hclsyntax.Body).Blocks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if b.Type != "provider" {
			continue
		}
		if len(b.Labels) != 1 || seen[b.Labels[0]] {
			return nil, invalidLock
		}
		address := b.Labels[0]
		addr, err := tfaddr.ParseProviderSource(address)
		if err != nil || addr.Validate() != nil || addr.String() != address {
			return nil, invalidLock
		}
		seen[address] = true
		if addr.IsBuiltIn() {
			continue
		}
		addressPath, err := filepath.Localize(address)
		if err != nil {
			return nil, invalidLock
		}
		selection, _, ds := hcldec.PartialDecode(b.Body, hcldec.ObjectSpec{
			"version": &hcldec.AttrSpec{Name: "version", Type: cty.String, Required: true},
			"hashes":  &hcldec.AttrSpec{Name: "hashes", Type: cty.List(cty.String)},
		}, nil)
		locked := selection.GetAttr("version")
		if ds.HasErrors() || locked.IsNull() {
			warnings = append(warnings, discoveryWarning{address, "invalid locked version or hashes" + initProvider})
			continue
		}
		v, err := version.NewSemver(locked.AsString())
		if err != nil || v.String() != locked.AsString() {
			warnings = append(warnings, discoveryWarning{address, "invalid locked version" + initProvider})
			continue
		}
		var hashes []string
		if list := selection.GetAttr("hashes"); !list.IsNull() {
			for _, hash := range list.AsValueSlice() {
				if !hash.IsNull() {
					hashes = append(hashes, hash.AsString())
				}
			}
		}
		dir := filepath.Join(dataDir, "providers", addressPath, v.String(), runtime.GOOS+"_"+runtime.GOARCH)
		binary, err := verifiedProvider(ctx, dir, addr.Type, hashes)
		if canceled := ctx.Err(); canceled != nil {
			return nil, canceled
		}
		if err != nil {
			reason, ok := err.(discoveryReason)
			if !ok {
				reason = unreadablePackage
			}
			warnings = append(warnings, discoveryWarning{address, reason})
			continue
		}
		binaries = append(binaries, binary)
		addresses = append(addresses, address)
	}
	for i, err := range r.attach(ctx, binaries) {
		if err != nil {
			reason := discoveryReason("provider startup or schema retrieval failed")
			if errors.Is(err, invalidSchema) {
				reason = "invalid or ambiguous provider schema"
			}
			warnings = append(warnings, discoveryWarning{addresses[i], reason})
		}
	}
	return warnings, nil
}

type packageFile struct {
	io.ReadCloser
	ctx context.Context
}

func (f packageFile) Read(b []byte) (int, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	return f.ReadCloser.Read(b)
}

func verifiedProvider(ctx context.Context, dir, name string, hashes []string) (string, error) {
	if !slices.ContainsFunc(hashes, func(h string) bool { return strings.HasPrefix(h, "h1:") }) {
		return "", discoveryReason("lockfile has no h1 package hash" + initProvider)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", discoveryReason("installed package is missing for this platform" + initProvider)
	}
	if err != nil {
		return "", unreadablePackage
	}
	files := map[string]string{}
	var binaries []string
	err = fs.WalkDir(os.DirFS(dir), ".", func(file string, d fs.DirEntry, err error) error {
		if canceled := ctx.Err(); canceled != nil {
			return canceled
		}
		if err != nil || d.IsDir() {
			return err
		}
		path, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(file)))
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return unreadablePackage
		}
		files[file] = path
		executable := info.Mode().Perm()&0111 != 0
		if runtime.GOOS == "windows" {
			executable = strings.EqualFold(filepath.Ext(path), ".exe")
		}
		if executable && !strings.ContainsRune(file, '/') && strings.HasPrefix(file, "terraform-provider-"+name) {
			binaries = append(binaries, path)
		}
		return nil
	})
	if err != nil {
		return "", unreadablePackage
	}
	hash, err := dirhash.Hash1(slices.Collect(maps.Keys(files)), func(file string) (io.ReadCloser, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := os.Open(files[file])
		if err != nil {
			return nil, err
		}
		return packageFile{f, ctx}, nil
	})
	if err != nil {
		return "", unreadablePackage
	}
	if !slices.Contains(hashes, hash) {
		return "", discoveryReason("installed package does not match any locked h1 hash" + initProvider)
	}
	if len(binaries) != 1 {
		return "", discoveryReason("installed package does not contain exactly one matching executable" + initProvider)
	}
	return binaries[0], nil
}
