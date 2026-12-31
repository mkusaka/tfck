package provider

import "strings"

// MissingType reports that a provider's complete schema is known and has no
// such resource, data source, ephemeral resource or action.
func (r *Registry) MissingType(resource string) (details Details, missing bool) {
	key := qualifiedResource(resource)
	address, name := resourceParts(key)
	if address == "" || r.schema(key) != nil {
		return Details{}, false
	}
	prefix := name[:strings.LastIndexByte(name, '.')+1]
	var names []string
	add := func(candidate string) {
		if kind, ok := strings.CutPrefix(candidate, prefix); ok && !strings.ContainsAny(kind, ".@") {
			names = append(names, kind)
		}
	}
	complete := address == builtinTerraform || r.types[ConfigurationKey(address)] != nil
	if complete {
		for candidate := range r.types {
			if from, kind := resourceParts(candidate); from == address {
				add(kind)
			}
		}
	} else if typ := address[strings.LastIndexByte(address, '/')+1:]; r.bindings[typ] == address && len(r.plain[typ]) > 0 {
		complete = true
		for candidate := range r.plain[typ][0] {
			add(candidate)
		}
	} else if archive := r.cached.archive(address); archive != nil {
		complete = true
		for candidate := range archive.types {
			add(candidate)
		}
	}
	if !complete {
		return Details{}, false
	}
	details.Suggestion, details.AmbiguousSuggestion = ClosestMatch(name[len(prefix):], names)
	return details, true
}
