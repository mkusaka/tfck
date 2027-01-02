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
		nested := f.nested != nil && strings.Count(path, ".") < 12
		if nested {
			f.nested = f.nested.limited(path+".", limits)
		}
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
			c := Constraint{Kind: limit.Kind, Min: limit.Min, Max: limit.Max, Pattern: limit.Pattern, Fields: limit.Fields, Values: limit.Values, IgnoreCase: limit.IgnoreCase, object: limit.Object, emptyPasses: limit.Optional}
			if len(c.Fields) == 0 {
				if c.Kind == "format" && c.Pattern == "ARN" && len(c.Values) > 0 {
					c.pattern, _ = regexp.Compile(c.Values[0])
				}
				matches := c.Kind == "regex" || c.Kind == "not_regex"
				if matches {
					c.pattern, _ = regexp.Compile(c.Pattern)
				}
				if matches && c.pattern == nil {
				} else if limit.Each {
					f.elements = append(slices.Clip(f.elements), c)
				} else {
					f.limits = append(slices.Clip(f.limits), c)
				}
				continue
			}
			target := b
			if c.object {
				if !nested {
					continue
				}
				target = f.nested
			}
			if slices.ContainsFunc(c.Fields, func(name string) bool {
				peer, ok := target.fields[name]
				return !ok || peer.readOnly || strings.Contains(name, ".")
			}) {
				continue
			}
			if c.object {
				f.nested.objectGroups = append(f.nested.objectGroups, c)
			} else if !f.readOnly {
				if out.groups == nil {
					out.groups = map[string][]Constraint{}
				}
				out.groups[name] = append(out.groups[name], c)
			}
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
	for name, v := range attrs {
		f := b.fields[name]
		if !f.isBlock || v == cty.NilVal || v.IsNull() || !v.IsKnown() {
			continue
		}
		raw, _ := v.Unmark()
		ty := raw.Type()
		if (ty.IsCollectionType() || ty.IsTupleType()) && raw.Length().RawEquals(cty.Zero) || f.mode == "map" && ty.Equals(cty.EmptyObject) {
			delete(out, name)
		}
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
		default:
			delete(out, name)
		}
	}
	return out
}

func (b *block) checkGroups(prefix string, attrs map[string]cty.Value, blocks NestedBlocks, overrides map[string][]Constraint, ds *diagnostics) {
	if len(b.groups) == 0 && len(b.objectGroups) == 0 {
		return
	}
	present := b.withBlocks(attrs, blocks)
	unknown := func(name string) bool {
		v := present[name]
		return blocks[name].UnknownCount || v != cty.NilVal && !v.IsKnown()
	}
	check := func(c Constraint, name, path string) {
		if prefix != "" && ((!c.object && unknown(name)) || slices.ContainsFunc(c.Fields, unknown)) {
			return
		}
		var found diagnostics
		c.checkGroup(name, present, &found)
		for _, d := range found {
			if d.Severity == "error" { // Unknown members leave it open.
				d.Attribute = path
				if f := b.fields[name]; c.object || f.sensitive || f.isBlock {
					d.Actual = ""
				}
				*ds = append(*ds, d)
			}
		}
	}
	for name, groups := range b.groups {
		if len(overrides[name]) == 0 {
			for _, group := range groups {
				check(group, name, fieldPath(prefix, name))
			}
		}
	}
	path := strings.TrimSuffix(prefix, ".")
	for _, group := range b.objectGroups {
		check(group, path[strings.LastIndexByte(path, '.')+1:], path)
	}
}
