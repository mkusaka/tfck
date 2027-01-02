package analysis

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

const catalogLockName = ".terraform.lock.hcl"

// Terraform selects provider versions once for the entire root, including
// child modules. A snapshot may shadow or remove the on-disk lockfile.
func (s *session) applyCatalogLock() {
	if !s.Provider.HasVersionedCatalog() {
		return
	}
	data, err := s.readCatalogLock()
	if errors.Is(err, os.ErrNotExist) || err == nil && data == nil {
		return
	}
	if err != nil {
		s.Provider = s.Provider.WithProviderPins(nil)
		return
	}
	s.Provider = s.Provider.WithProviderPins(s.catalogPins(data))
}

func (s *session) readCatalogLock() ([]byte, error) {
	if data, ok := s.Files[catalogLockName]; ok {
		return data, nil
	}
	return s.Disk.catalogLock(s.Root)
}

func (d *Disk) catalogLock(dir string) ([]byte, error) {
	data, err := once(&d.shared().locks, dir, func() ([]byte, error) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		info, err := root.Lstat(catalogLockName)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, os.ErrInvalid
		}
		return root.ReadFile(catalogLockName)
	})
	d.note(builtin.Look{Name: lookLock, File: dir}, outcome(err, data))
	return data, err
}

// Never expose parser diagnostics or lockfile values in analyzer output.
func (s *session) catalogPins(data []byte) map[string]string {
	entry := s.Cache.parse(catalogLockName, data, func() (*hcl.File, hcl.Diagnostics) {
		return hclsyntax.ParseConfig(data, catalogLockName, hcl.InitialPos)
	})
	if entry.diagnostics.HasErrors() || entry.file == nil {
		return nil
	}
	pins := make(map[string]string)
	for _, block := range entry.file.Body.(*hclsyntax.Body).Blocks {
		if block.Type != "provider" {
			continue
		}
		version := block.Body.Attributes["version"]
		if len(block.Labels) != 1 || block.Labels[0] == "" || provider.SourceAddress(block.Labels[0]) != block.Labels[0] || pins[block.Labels[0]] != "" || version == nil {
			return nil
		}
		v, ds := version.Expr.Value(nil)
		if ds.HasErrors() || !v.IsKnown() || v.IsNull() || v.Type() != cty.String || v.AsString() == "" {
			return nil
		}
		pins[block.Labels[0]] = v.AsString()
	}
	return pins
}

// LockedConstraints applies the same provider selection as Analyze.
// A false result means that a catalog could not be used for this resource.
func LockedConstraints(opt Options, resource, attribute string) ([]provider.Constraint, bool) {
	if opt.Provider == nil {
		return []provider.Constraint{}, true
	}
	if opt.Root == "" {
		opt.Root = "."
	}
	if !opt.Provider.HasVersionedCatalog() {
		return opt.Provider.Constraints(resource, attribute), true
	}
	s := session{Options: opt.withShared(), ctx: context.Background(), sources: map[string][]byte{}, seen: map[string]bool{}}
	s.applyCatalogLock()
	m := s.newModule(nil, ".", "", nil)
	_ = m.read()
	_, typ, found := strings.Cut(resource, ".")
	if !found {
		typ = resource
	}
	key := provider.ResourceKey(m.resourceProvider(typ, nil), resource)
	return s.Provider.Constraints(key, attribute), s.Provider.CatalogAvailable(key)
}
