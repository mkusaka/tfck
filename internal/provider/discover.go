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

// AttachDiscovered starts verified providers from an initialized root. A bad
// lockfile prevents discovery; individual package failures leave other providers
// available. Returned messages never include filesystem paths.
func (r *Registry) AttachDiscovered(ctx context.Context, root string) (warnings []error, err error) {
	const lock = ".terraform.lock.hcl"
	lockPath := filepath.Join(root, lock)
	info, err := os.Lstat(lockPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("Cannot read provider lockfile" + initProvider)
	}
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return nil, errors.New("Cannot read provider lockfile" + initProvider)
	}
	file, ds := hclsyntax.ParseConfig(data, lock, hcl.InitialPos)
	invalidLock := errors.New("Invalid provider lockfile" + initProvider)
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
			warnings = append(warnings, fmt.Errorf("Provider %s: invalid locked version or hashes%s", address, initProvider))
			continue
		}
		v, err := version.NewSemver(locked.AsString())
		if err != nil || v.String() != locked.AsString() {
			warnings = append(warnings, fmt.Errorf("Provider %s: invalid locked version%s", address, initProvider))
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
		binary, err := verifiedProvider(dir, addr.Type, hashes)
		if err != nil {
			warnings = append(warnings, fmt.Errorf("Provider %s: %w", address, err))
			continue
		}
		binaries = append(binaries, binary)
		addresses = append(addresses, address)
	}
	for i, err := range r.attach(ctx, binaries) {
		if err != nil {
			warnings = append(warnings, fmt.Errorf("Provider %s: %w", addresses[i], err))
		}
	}
	return warnings, nil
}

func verifiedProvider(dir, name string, hashes []string) (string, error) {
	if !slices.ContainsFunc(hashes, func(h string) bool { return strings.HasPrefix(h, "h1:") }) {
		return "", errors.New("lockfile has no h1 package hash" + initProvider)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("installed package is missing for this platform" + initProvider)
	}
	unreadable := errors.New("cannot verify installed package" + initProvider)
	if err != nil {
		return "", unreadable
	}
	files := map[string]string{}
	var binaries []string
	err = fs.WalkDir(os.DirFS(dir), ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		path, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(file)))
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return unreadable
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
		return "", unreadable
	}
	hash, err := dirhash.Hash1(slices.Collect(maps.Keys(files)), func(file string) (io.ReadCloser, error) {
		return os.Open(files[file])
	})
	if err != nil {
		return "", unreadable
	}
	if !slices.Contains(hashes, hash) {
		return "", errors.New("installed package does not match any locked h1 hash" + initProvider)
	}
	if len(binaries) != 1 {
		return "", errors.New("installed package does not contain exactly one matching executable" + initProvider)
	}
	return binaries[0], nil
}
