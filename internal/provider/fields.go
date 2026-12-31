package provider

import (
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
	source := r.source[qualifiedResource(resource)]
	var out []Field
	for name, f := range b.fields {
		if f.readOnly || f.deprecated {
			continue
		}
		field := Field{Name: name, Required: f.required || f.isBlock && f.min > 0, Block: f.isBlock}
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
		field.Limit = strings.Join(texts, ", ")
		out = append(out, field)
	}
	slices.SortFunc(out, func(a, b Field) int { return strings.Compare(a.Name, b.Name) })
	return out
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
		_, name, _ := strings.CutLast(key, "/")
		add(name)
	}
	if r.cached != nil {
		for address := range r.cached.providers {
			if archive := r.cached.archive(address); archive != nil {
				for name := range archive.types {
					add(name)
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
