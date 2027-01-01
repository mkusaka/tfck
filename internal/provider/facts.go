package provider

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/zclconf/go-cty/cty"

	"github.com/mkusaka/tfck/internal/provider/source"
)

// WithSource adds what the source of the locked providers says about values.
// A live provider or a reviewed catalog takes precedence.
func (r *Registry) WithSource(facts SourceFacts) {
	r.source, r.sourced, r.sourceVersions = facts.Types, new(sync.Map), facts.Versions
}

// KnownInPlan reports whether a provider can compute a result during planning.
// Only its source tells. Without it, this is assumed of collections of objects:
// aws_acm_certificate.domain_validation_options is the usual for_each argument.
func (r *Registry) KnownInPlan(resource, attribute string) bool {
	key := qualifiedResource(resource)
	address, _ := resourceParts(key)
	if slices.Contains(r.facts(key).Planned, attribute) {
		return true
	}
	if r.sourceVersions[address] != "" {
		return false
	}
	t := r.Type(resource)
	if !t.IsObjectType() || !t.HasAttribute(attribute) {
		return false
	}
	t = t.AttributeType(attribute)
	return t.IsCollectionType() && t.ElementType().IsObjectType()
}

// limited copies a block with the limits of its fields.
func (b *block) limited(prefix string, limits map[string][]source.Limit) *block {
	out := *b
	out.fields = make(map[string]field, len(b.fields))
	for name, f := range b.fields {
		path := prefix + name
		for _, limit := range limits[path] {
			if limit.Kind == "block_count" {
				if f.isBlock && (f.mode == "list" || f.mode == "set") && f.min == 0 && f.max == 0 {
					f.min, f.max = uint64(max(limit.Min, 0)), uint64(max(limit.Max, 0))
					f.allowZero = limit.Optional
					if f.min > 0 && !f.allowZero {
						out.required = append(slices.Clip(out.required), name)
					}
				}
				continue
			}
			c := Constraint{Kind: limit.Kind, Min: limit.Min, Max: limit.Max, Pattern: limit.Pattern, Fields: limit.Fields, Values: limit.Values, IgnoreCase: limit.IgnoreCase}
			if len(c.Fields) == 0 {
				if c.Kind == "regex" {
					c.pattern, _ = regexp.Compile(c.Pattern)
				}
				if c.Kind == "regex" && c.pattern == nil {
				} else if limit.Each {
					f.elements = append(slices.Clip(f.elements), c)
				} else {
					f.limits = append(slices.Clip(f.limits), c)
				}
				continue
			}
			if prefix == "" && !slices.ContainsFunc(append([]string{name}, c.Fields...), func(name string) bool {
				_, ok := b.fields[name]
				return !ok
			}) {
				if out.groups == nil {
					out.groups = map[string][]Constraint{}
				}
				out.groups[name] = append(out.groups[name], c)
			}
		}
		if f.nested != nil && strings.Count(path, ".") < 12 {
			f.nested = f.nested.limited(path+".", limits)
		}
		out.fields[name] = f
	}
	return &out
}

// withBlocks adds to the arguments whether each kind of block is there, for
// rules about which of them go together.
func (b *block) withBlocks(attrs map[string]cty.Value, blocks NestedBlocks) map[string]cty.Value {
	out := maps.Clone(attrs)
	if out == nil {
		out = map[string]cty.Value{}
	}
	for name, group := range blocks {
		if !b.fields[name].isBlock {
			continue
		}
		switch {
		case group.AdditionalMin > 0, slices.ContainsFunc(group.Instances, func(item BlockInstance) bool { return !item.Sample }):
			out[name] = cty.True
		case group.UnknownCount:
			out[name] = cty.UnknownVal(cty.Bool)
		}
	}
	return out
}
