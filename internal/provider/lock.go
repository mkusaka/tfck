package provider

import "maps"

// HasVersionedCatalog allows analyses without manifests to avoid lockfile I/O.
func (r *Registry) HasVersionedCatalog() bool { return len(r.provenance) > 0 }

// WithProviderPins returns a read-only view for one root module. A nil map
// means a present lockfile could not be decoded. An absent provider selection
// says nothing about the reviewed version. The caller retains ownership of
// the original registry and its live connections.
func (r *Registry) WithProviderPins(pins map[string]string) *Registry {
	var view *Registry
	for name, src := range r.provenance {
		pin, found := pins[src.Provider]
		if pins != nil && (!found || pin == src.Version) {
			continue
		}
		if view == nil {
			copy := *r
			view = &copy
			view.clients = nil
			view.rules = maps.Clone(r.rules)
			view.blocked = make(map[string]string)
		}
		delete(view.rules, name)
		if pins == nil {
			view.blocked[name] = "Cannot verify the provider lockfile. Versioned catalog checks were skipped."
		} else {
			view.blocked[name] = "The locked provider version differs from the reviewed catalog. Refresh the catalog to enable these checks."
		}
	}
	if view != nil {
		return view
	}
	return r
}

// DiagnosticProvenance identifies the reviewed catalog behind a finding.
// With a stale catalog, only the drift finding relates to that version.
func (r *Registry) DiagnosticProvenance(name, code string) (string, string, bool) {
	if r.blocked[qualifiedResource(name)] != "" && code != "TFCK-V011" {
		return "", "", false
	}
	return r.Provenance(name)
}

// CatalogAvailable distinguishes no declared constraints from suppressed rules.
func (r *Registry) CatalogAvailable(resource string) bool {
	return r.blocked[qualifiedResource(resource)] == ""
}
