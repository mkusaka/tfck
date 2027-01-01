package provider

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Field describes an argument or nested block that a configuration can set.
type Field struct {
	Name, Type      string
	Required, Block bool
	Values          []string `json:",omitempty"` // The only ones permitted.
	Limit, Default  string   // As far as the source of the provider tells.
	Replaces        bool     // A change creates a new object.
}

// PlainAttribute reports whether a name is an argument that cannot be written
// as blocks. Older providers accept both forms for lists of objects.
func (r *Registry) PlainAttribute(resource, name string) bool {
	b := r.schema(resource)
	if b == nil {
		return false
	}
	f, ok := b.fields[name]
	return ok && !f.isBlock && !((f.ty.IsListType() || f.ty.IsSetType()) && f.ty.ElementType().IsObjectType())
}

// Fields lists what can be set at a block path of a resource. It leaves out
// computed-only and deprecated arguments.
func (r *Registry) Fields(resource string, path []string) []Field {
	b := r.schema(resource)
	for _, name := range path {
		if b == nil {
			return nil
		}
		b = b.fields[name].nested
	}
	if b == nil {
		return nil
	}
	source := r.facts(qualifiedResource(resource))
	related := map[string][]string{} // What is said about a group concerns each member.
	for _, subject := range slices.Sorted(maps.Keys(b.groups)) {
		for _, c := range b.groups[subject] {
			for _, member := range append([]string{subject}, c.Fields...) {
				related[member] = append(related[member], c.Expectation(subject))
			}
		}
	}
	if len(path) > 0 {
		for _, c := range b.objectGroups {
			if c.Kind != "at_least_one_of" { // The object itself satisfies this validator.
				for _, member := range c.Fields {
					related[member] = append(related[member], c.Expectation(path[len(path)-1]))
				}
			}
		}
	}
	var out []Field
	for name, f := range b.fields {
		if f.readOnly || f.deprecated {
			continue
		}
		field := Field{Name: name, Required: f.required || f.isBlock && f.min > 0 && !f.allowZero, Block: f.isBlock}
		if !f.isBlock {
			field.Type = TypeName(f.ty)
		}
		full := strings.Join(append(slices.Clone(path), name), ".")
		field.Default, field.Replaces = source.Defaults[full], slices.Contains(source.Replace, full)
		limits := f.limits
		if len(limits) == 0 && f.documented != nil {
			limits = []Constraint{*f.documented}
		}
		var texts []string
		for _, c := range limits {
			if c.Kind == "enum" {
				field.Values = c.Values
			} else {
				texts = append(texts, c.Expectation(name))
			}
		}
		if f.isBlock && f.max > 0 {
			texts = append(texts, fmt.Sprintf("at most %d", f.max))
		}
		field.Limit = strings.Join(append(texts, related[name]...), "; ")
		out = append(out, field)
	}
	slices.SortFunc(out, func(a, b Field) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (c *schemaCache) addresses() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := map[string]bool{}
	for address := range c.providers {
		seen[address] = true
	}
	if c.permits != nil {
		if c.available == nil {
			c.available = availableSchemas(c.dir)
		}
		for address := range c.available {
			seen[address] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// TypeNames lists the types with a schema: resources for an empty kind, or
// data or ephemeral.
func (r *Registry) TypeNames(kind string) []string {
	prefix := ""
	if kind != "" {
		prefix = kind + "."
	}
	seen := map[string]bool{}
	add := func(name string) {
		if rest, ok := strings.CutPrefix(name, prefix); ok && rest != "" && !strings.ContainsAny(rest, ".@/") {
			seen[rest] = true
		}
	}
	for key := range r.types {
		_, name := resourceParts(key)
		add(name)
	}
	if r.cached != nil {
		for _, address := range r.cached.addresses() {
			if archive := r.cached.archive(address); archive != nil {
				for name := range archive.types {
					add(name)
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
