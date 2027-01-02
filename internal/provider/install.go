package provider

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/hashicorp/go-version"
)

// InstallSchemas caches the schemas of the providers that a root needs, given
// with their constraints, and completes its lockfile like terraform init. It
// returns the providers that it read. With keep, it leaves their executables in
// OwnDataDir, for validation by the providers.
func InstallSchemas(ctx context.Context, root string, needs map[string]string, keep bool, log io.Writer) ([]string, error) {
	lockPath := filepath.Join(root, ".terraform.lock.hcl")
	var locked []lockedProvider
	if _, err := os.Lstat(lockPath); err == nil {
		var warnings []error
		if locked, warnings, err = readLockedProviders(ctx, root); err != nil || len(warnings) > 0 {
			return nil, errors.Join(append(warnings, err)...)
		}
	}
	selected := map[string]lockedProvider{}
	for _, p := range locked {
		selected[p.address] = p
	}
	var addresses []string
	for address := range needs {
		if address != builtinTerraform {
			addresses = append(addresses, address)
		}
	}
	slices.Sort(addresses)
	read := make([]string, len(addresses))
	errs := make([]error, len(addresses))
	done := make([]lockedProvider, len(addresses))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, address := range addresses {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			p, ok := selected[address]
			if !ok {
				release, err := FindRelease(ctx, address, needs[address])
				if err != nil {
					errs[i] = fmt.Errorf("%s: %w", address, err)
					return
				}
				p = lockedProvider{address: address, version: release.Version}
			}
			if keep {
				if err := (Release{p.address, p.version}).keep(ctx, root); err != nil {
					errs[i] = fmt.Errorf("%s %s: %w", p.address, p.version, err)
					return
				}
			}
			var fresh bool
			if p.hashes, fresh, errs[i] = (Release{p.address, p.version}).ensure(ctx, p.hashes); errs[i] != nil {
				errs[i] = fmt.Errorf("%s %s: %w", p.address, p.version, errs[i])
			} else if done[i] = p; fresh {
				read[i] = p.address + " " + p.version
			}
		})
	}
	wg.Wait()
	read = slices.DeleteFunc(read, func(s string) bool { return s == "" })
	// Complete the lockfile only with all providers: Terraform would reject it.
	if err := errors.Join(errs...); err != nil {
		return read, err
	}
	changed := false
	for _, p := range done {
		old, ok := selected[p.address]
		changed = changed || !ok || !slices.Equal(old.hashes, p.hashes)
		selected[p.address] = p
	}
	if !changed {
		return read, nil
	}
	if err := writeLockfile(lockPath, selected, needs); err != nil {
		return read, err
	}
	fmt.Fprintln(log, "Updated .terraform.lock.hcl. Commit it to keep provider versions and hashes.")
	return read, nil
}

// keep installs the executable where AttachDiscovered looks for it.
func (p Release) keep(ctx context.Context, root string) error {
	name, err := filepath.Localize(p.Address)
	if err != nil {
		return err
	}
	dir := filepath.Join(root, filepath.FromSlash(OwnDataDir), "providers", name, p.Version, runtime.GOOS+"_"+runtime.GOARCH)
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	if _, _, err = p.fetch(ctx, dir); err != nil {
		os.RemoveAll(dir) // It would look installed.
	}
	return err
}

// ensure caches the schemas of a release, whose package must have one of the
// locked hashes, if there are any. It returns all hashes of the release.
func (p Release) ensure(ctx context.Context, locked []string) (hashes []string, fresh bool, err error) {
	hash, cached := CachedRelease(p.Address, p.Version)
	if cached && slices.Contains(locked, hash) {
		return locked, false, nil
	}
	api, err := providerEndpoint(ctx, p.Address)
	if err != nil {
		return nil, false, err
	}
	found, err := p.describe(ctx, api)
	if err != nil {
		return nil, false, err
	}
	if !cached {
		if hash, err = p.CacheSchemas(ctx); err != nil {
			return nil, false, err
		}
	}
	if len(locked) > 0 && !slices.Contains(locked, hash) && !slices.Contains(locked, "zh:"+found.Shasum) {
		return nil, false, errors.New("the package in the registry has none of the hashes in the lockfile")
	}
	all, err := found.checksums(ctx)
	if err != nil {
		return nil, false, err
	}
	hashes = append(append(slices.Clone(locked), hash), all...)
	slices.Sort(hashes)
	return slices.Compact(hashes), !cached, nil
}

var checksumLine = regexp.MustCompile(`^([0-9a-f]{64})\s+\S+$`)

// checksums lists the packages for all platforms, for the lockfile.
func (d packageInfo) checksums(ctx context.Context) ([]string, error) {
	link, err := resolve(d.about, d.ShasumsURL)
	if err != nil {
		return nil, err
	}
	body, err := download(ctx, link)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var out []string
	lines := bufio.NewScanner(io.LimitReader(body, 1<<20))
	for lines.Scan() {
		if m := checksumLine.FindStringSubmatch(lines.Text()); m != nil {
			out = append(out, "zh:"+m[1])
		}
	}
	if !slices.Contains(out, "zh:"+d.Shasum) {
		return nil, errors.New("the registry gives two checksums for one package")
	}
	return out, nil
}

// writeLockfile writes what terraform init would write.
func writeLockfile(path string, selected map[string]lockedProvider, needs map[string]string) error {
	var b strings.Builder
	b.WriteString("# This file is maintained automatically by \"terraform init\".\n# Manual edits may be lost in future updates.\n")
	for _, address := range slices.Sorted(maps.Keys(selected)) {
		p := selected[address]
		if _, needed := needs[address]; !needed {
			continue // Terraform removes it as well.
		}
		fmt.Fprintf(&b, "\nprovider %q {\n", address)
		if constraints := canonicalConstraints(needs[address]); constraints != "" {
			fmt.Fprintf(&b, "  version     = %q\n  constraints = %q\n", p.version, constraints)
		} else {
			fmt.Fprintf(&b, "  version = %q\n", p.version)
		}
		b.WriteString("  hashes = [\n")
		for _, hash := range p.hashes {
			fmt.Fprintf(&b, "    %q,\n", hash)
		}
		b.WriteString("  ]\n}\n")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".terraform.lock.hcl.*")
	if err != nil {
		return errors.New("cannot write .terraform.lock.hcl")
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(b.String())
	if errors.Join(err, f.Chmod(0o644), f.Close()) != nil || os.Rename(f.Name(), path) != nil {
		return errors.New("cannot write .terraform.lock.hcl")
	}
	return nil
}

var constraintPart = regexp.MustCompile(`^\s*(=|!=|>=|<=|>|<|~>)?\s*v?([0-9]+(?:\.[0-9]+)*)(\S*)\s*$`)

// canonicalConstraints joins constraints in the form of a lockfile.
func canonicalConstraints(text string) string {
	type part struct {
		op, text string
		v        *version.Version
	}
	var parts []part
	for piece := range strings.SplitSeq(text, ",") {
		m := constraintPart.FindStringSubmatch(piece)
		if m == nil {
			continue
		}
		number := m[2]
		if m[1] != "~>" {
			for strings.Count(number, ".") < 2 {
				number += ".0"
			}
		}
		v, err := version.NewVersion(number + m[3])
		if err != nil {
			continue
		}
		shown := m[1] + " " + number + m[3]
		if m[1] == "" || m[1] == "=" {
			shown = number + m[3]
		}
		parts = append(parts, part{m[1], shown, v})
	}
	slices.SortStableFunc(parts, func(a, b part) int { return cmp.Or(a.v.Compare(b.v), cmp.Compare(a.op, b.op)) })
	var out []string
	for _, p := range parts {
		if !slices.Contains(out, p.text) {
			out = append(out, p.text)
		}
	}
	return strings.Join(out, ", ")
}
