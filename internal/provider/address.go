package provider

import (
	"maps"
	"math"
	"slices"
	"strings"

	tfaddr "github.com/hashicorp/terraform-registry-address"
	"github.com/mkusaka/tfck/internal/provider/source"
)

const builtinTerraform = "terraform.io/builtin/terraform"

// SourceAddress normalizes a Terraform provider source, without guessing a namespace.
func SourceAddress(source string) string {
	addr, err := tfaddr.ParseProviderSource(source)
	if err != nil || addr.Validate() != nil {
		return ""
	}
	return addr.String()
}

func ImpliedSource(local string) string {
	name, err := tfaddr.ParseProviderPart(local)
	if err != nil {
		return ""
	}
	if name == "terraform" {
		return builtinTerraform
	}
	return string(tfaddr.DefaultProviderRegistryHost) + "/hashicorp/" + name
}

// ResourceKey identifies one provider's schema type. The type includes a mode
// prefix for data sources and ephemeral resources.
func ResourceKey(address, name string) string { return address + "/" + name }

func resourceParts(resource string) (address, name string) {
	if before, after, ok := strings.CutLast(resource, "/"); ok {
		return before, after
	}
	local := strings.TrimPrefix(strings.TrimPrefix(resource, "data."), "ephemeral.")
	local, _, _ = strings.Cut(local, "_")
	return ImpliedSource(local), resource
}

func qualifiedResource(resource string) string {
	if strings.ContainsRune(resource, '/') {
		return resource
	}
	address, name := resourceParts(resource)
	return ResourceKey(address, name)
}

// schema returns a type with the limits from the source of its provider. A
// live provider checks them itself.
func (r *Registry) schema(resource string) *block {
	b := r.declaredSchema(resource)
	key := qualifiedResource(resource)
	facts := r.facts(key)
	limits := facts.Limits
	if b == nil || b.rpc != nil || len(limits) == 0 && len(facts.Integers) == 0 {
		return b
	}
	if known, ok := r.sourced.Load(key); ok {
		return known.(*block)
	}
	if len(facts.Integers) > 0 {
		limits = maps.Clone(limits)
		if limits == nil {
			limits = map[string][]source.Limit{}
		}
		for _, name := range facts.Integers {
			if !slices.ContainsFunc(limits[name], func(c source.Limit) bool { return len(c.Fields) == 0 }) {
				limits[name] = append(slices.Clip(limits[name]), source.Limit{Kind: "integer_range", Min: math.MinInt64, Max: math.MaxInt64})
			}
		}
	}
	known, _ := r.sourced.LoadOrStore(key, b.limited("", limits))
	return known.(*block)
}

// facts returns what the source of the provider says about a type.
func (r *Registry) facts(key string) source.Facts {
	if f, ok := r.source[key]; ok || r.sourced == nil {
		return f
	}
	address, name := resourceParts(key)
	type assumedFacts struct{ address, version string }
	v := r.AssumedVersions()[address]
	if v == "" {
		return source.Facts{}
	}
	id := assumedFacts{address, v}
	types, ok := r.sourced.Load(id)
	if !ok {
		read, _ := readReplacements(address, v)
		types, _ = r.sourced.LoadOrStore(id, read)
	}
	return types.(map[string]source.Facts)[name]
}

func (r *Registry) declaredSchema(resource string) *block {
	key := qualifiedResource(resource)
	address, name := resourceParts(key)
	if address == "" {
		return nil
	}
	b := r.types[key]
	if b != nil && b.rpc != nil {
		return b
	}
	if len(r.plain) > 0 {
		typ := address[strings.LastIndexByte(address, '/')+1:]
		if r.bindings[typ] == address {
			if live := r.plain[typ][0][name]; live != nil {
				return live
			}
		}
	}
	if b != nil || address == builtinTerraform {
		return b
	}
	if name == configName {
		// Configurations and functions have no resource-type fallback.
		return r.cached.lookup(key, address, name)
	}
	b = r.types[name]
	for typ, group := range r.plain {
		if r.bindings[typ] != "" {
			continue
		}
		for _, schemas := range group {
			if unbound := schemas[name]; unbound != nil {
				if b != nil {
					return nil
				}
				b = unbound
			}
		}
	}
	if b == nil {
		b = r.cached.lookup(key, address, name)
	}
	return b
}

func (r *Registry) NeedsProviderSources() bool { return len(r.plain) > 0 }

// WithProviderSources binds recognizable plain executables per analysis, so an
// editor can share the same connections across unrelated workspaces.
func (r *Registry) WithProviderSources(sources map[string]bool) (*Registry, error) {
	view := *r
	view.clients = nil
	view.bindings = make(map[string]string)
	for address := range sources {
		typ := address[strings.LastIndexByte(address, '/')+1:]
		if r.plain[typ] == nil {
			continue
		}
		if _, found := view.bindings[typ]; found {
			view.bindings[typ] = ""
		} else {
			view.bindings[typ] = address
		}
	}
	for typ, address := range view.bindings {
		if address != "" && (len(r.plain[typ]) > 1 || r.attached[address]) {
			return nil, ErrDuplicateProvider
		}
	}
	return &view, nil
}
