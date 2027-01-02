package provider

import (
	"context"
	"strings"
)

// SourceOf finds the address of a provider that an excerpt uses without naming
// its source: that of a schema file, of the lockfile, or of a cached schema. It
// returns nothing if the name means a provider of HashiCorp, as it does for
// Terraform, or if several providers have it.
func (r *Registry) SourceOf(local string) string {
	implied := ImpliedSource(local)
	pick := func(addresses map[string]bool) string {
		found := ""
		for address := range addresses {
			if !strings.HasSuffix(address, "/"+local) {
				continue
			}
			if address == implied || found != "" {
				return ""
			}
			found = address
		}
		return found
	}
	files, locked, cached := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for key := range r.types {
		address, _ := resourceParts(key)
		files[address] = true
	}
	if files[implied] {
		return ""
	}
	if c := r.cached; c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		for address, p := range c.providers {
			locked[address] = len(p.hashes) > 0
		}
		if c.available == nil {
			c.available = availableSchemas(c.dir)
		}
		for address := range c.available {
			cached[address] = true
		}
	}
	if found := pick(files); found != "" {
		return found
	}
	if locked[implied] {
		return ""
	}
	if found := pick(locked); found != "" || cached[implied] {
		return found
	}
	return pick(cached)
}

// AttachSchemas starts trusted executables like Attach, takes their schemas and
// stops them again. They validate nothing.
func (r *Registry) AttachSchemas(ctx context.Context, binaries ...string) error {
	err := r.Attach(ctx, binaries...)
	r.Close()
	r.clients = nil
	return err
}

// CachedRelease returns the hash of the package whose schemas are cached for an
// exact version.
func CachedRelease(address, version string) (hash string, ok bool) {
	dir := schemaCacheDir()
	if dir == "" {
		return "", false
	}
	for _, id := range availableSchemas(dir)[address] {
		if id.Version == version {
			return id.Hash, true
		}
	}
	return "", false
}
