package provider

import (
	"slices"
	"strings"
)

// Field describes an argument or nested block that a configuration can set.
type Field struct {
	Name, Type      string
	Required, Block bool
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
	var out []Field
	for name, f := range b.fields {
		if f.readOnly || f.deprecated {
			continue
		}
		field := Field{Name: name, Required: f.required || f.isBlock && f.min > 0, Block: f.isBlock}
		if !f.isBlock {
			field.Type = TypeName(f.ty)
		}
		out = append(out, field)
	}
	slices.SortFunc(out, func(a, b Field) int { return strings.Compare(a.Name, b.Name) })
	return out
}
