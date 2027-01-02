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

const initProvider = "; run tfck init --keep-providers or pass --provider-bin"

// OwnDataDir holds what tfck init installs, relative to the root. It is inside
// .terraform so that existing ignore rules cover it.
const OwnDataDir = ".terraform/tfck"

type discoveryReason string

func (r discoveryReason) Error() string { return string(r) }

const (
	unreadableLock    discoveryReason = "Cannot read provider lockfile" + initProvider
	invalidLock       discoveryReason = "Invalid provider lockfile" + initProvider
	unreadablePackage discoveryReason = unverifiedPackage + initProvider
)

type discoveryWarning struct {
	address string
	reason  discoveryReason
}

func (w discoveryWarning) Error() string { return DiscoveryMessage(w) }

// DiscoveryMessage renders only verified provider addresses and fixed reasons.
// Do not send arbitrary underlying errors to editor clients.
func DiscoveryMessage(err error) string {
	var warning discoveryWarning
	var reason discoveryReason
	switch {
	case errors.As(err, &warning):
		return fmt.Sprintf("Provider %s: %s", warning.address, string(warning.reason))
	case errors.As(err, &reason):
		return string(reason)
	default:
		return "Provider discovery failed"
	}
}

type lockedProvider struct {
	address, version string
	hashes           []string
}

func readLockedProviders(ctx context.Context, root string) (selections []lockedProvider, warnings []error, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	const lock = ".terraform.lock.hcl"
	lockPath := filepath.Join(root, lock)
	info, err := os.Lstat(lockPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, unreadableLock
	}
	f, err := os.Open(lockPath)
	if err != nil {
		return nil, nil, unreadableLock
	}
	defer f.Close()
	const maxLockBytes = 4 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxLockBytes+1))
	if err != nil || len(data) > maxLockBytes {
		return nil, nil, unreadableLock
	}
	file, ds := hclsyntax.ParseConfig(data, lock, hcl.InitialPos)
	if ds.HasErrors() {
		return nil, nil, invalidLock
	}
	seen := make(map[string]bool)
	for _, b := range file.Body.(*hclsyntax.Body).Blocks {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if b.Type != "provider" {
			continue
		}
		if len(b.Labels) != 1 || seen[b.Labels[0]] {
			return nil, nil, invalidLock
		}
		address := b.Labels[0]
		addr, err := tfaddr.ParseProviderSource(address)
		if err != nil || addr.Validate() != nil || addr.String() != address {
			return nil, nil, invalidLock
		}
		seen[address] = true
		if addr.IsBuiltIn() {
			continue
		}
		selection, _, ds := hcldec.PartialDecode(b.Body, hcldec.ObjectSpec{
			"version": &hcldec.AttrSpec{Name: "version", Type: cty.String, Required: true},
			"hashes":  &hcldec.AttrSpec{Name: "hashes", Type: cty.List(cty.String)},
		}, nil)
		locked := selection.GetAttr("version")
		if ds.HasErrors() || !locked.IsKnown() || locked.IsNull() {
			warnings = append(warnings, discoveryWarning{address, "invalid locked version or hashes" + initProvider})
			continue
		}
		v, err := version.NewSemver(locked.AsString())
		if err != nil || v.String() != locked.AsString() {
			warnings = append(warnings, discoveryWarning{address, "invalid locked version" + initProvider})
			continue
		}
		var hashes []string
		if list := selection.GetAttr("hashes"); list.IsKnown() && !list.IsNull() {
			for _, hash := range list.AsValueSlice() {
				if hash.IsKnown() && !hash.IsNull() {
					hashes = append(hashes, hash.AsString())
				}
			}
		}
		selections = append(selections, lockedProvider{address, v.String(), hashes})
	}
	return selections, warnings, nil
}

// AttachDiscovered starts verified providers and caches their schemas. A bad
// lockfile prevents discovery; failing providers do not block the others.
// Successful entries contain only a source address and version.
func (r *Registry) AttachDiscovered(ctx context.Context, root string) (cached []string, warnings []error, err error) {
	selections, warnings, err := readLockedProviders(ctx, root)
	if err != nil {
		return nil, nil, err
	}
	dataDir := os.Getenv("TF_DATA_DIR")
	if dataDir == "" {
		dataDir = ".terraform"
	}
	if !filepath.IsAbs(dataDir) {
		dataDir = filepath.Join(root, dataDir)
	}
	var binaries []providerBinary
	for _, p := range selections {
		addressPath, err := filepath.Localize(p.address)
		if err != nil {
			return nil, nil, invalidLock
		}
		var binary, hash string
		for _, data := range []string{dataDir, filepath.Join(root, filepath.FromSlash(OwnDataDir))} {
			dir := filepath.Join(data, "providers", addressPath, p.version, runtime.GOOS+"_"+runtime.GOARCH)
			if data != dataDir {
				if _, missing := os.Stat(dir); missing != nil {
					break // Keep the reason from the main directory.
				}
			}
			if binary, hash, err = verifiedProvider(ctx, dir, filepath.Base(addressPath), p.hashes); err == nil {
				break
			}
		}
		if canceled := ctx.Err(); canceled != nil {
			return nil, nil, canceled
		}
		if err != nil {
			var reason discoveryReason
			ok := errors.As(err, &reason)
			if !ok {
				reason = unreadablePackage
			}
			warnings = append(warnings, discoveryWarning{p.address, reason})
			continue
		}
		binaries = append(binaries, providerBinary{path: binary, address: p.address, version: p.version, verifiedHash: hash})
	}
	cached, failures := r.attach(ctx, binaries)
	for i, err := range failures {
		if err == nil {
			continue
		}
		reason := discoveryReason("provider startup or schema retrieval failed")
		switch {
		case errors.Is(err, invalidSchema), errors.Is(err, ErrDuplicateProvider):
			reason = "invalid or ambiguous provider schema"
		case errors.Is(err, errSchemaCacheWrite):
			reason = "cannot write schema cache"
		}
		warnings = append(warnings, discoveryWarning{binaries[i].address, reason})
	}
	return cached, warnings, ctx.Err()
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

func verifiedProvider(ctx context.Context, dir, name string, hashes []string) (string, string, error) {
	hasH1 := slices.ContainsFunc(hashes, func(h string) bool { return strings.HasPrefix(h, "h1:") })
	if !hasH1 {
		return "", "", discoveryReason(noPackageHash + initProvider)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", discoveryReason("installed package is missing for this platform" + initProvider)
	}
	if err != nil {
		return "", "", unreadablePackage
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
		return "", "", unreadablePackage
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
	if reason := providerPackageFailure(hasH1, slices.Contains(hashes, hash), len(binaries) == 1, err == nil); reason != "" {
		return "", "", discoveryReason(reason + initProvider)
	}
	return binaries[0], hash, nil
}
