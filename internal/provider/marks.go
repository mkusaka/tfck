package provider

import (
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

// MarkSensitive applies schema annotations without losing existing value
// marks. A whole unknown container is marked if a child could be sensitive.
func (r *Registry) MarkSensitive(resource, attribute string, v cty.Value) cty.Value {
	return r.mark(resource, attribute, v, false)
}

// MarkResult does the same for what references read. A write-only argument is
// null there, and Terraform marks it only if the schema says sensitive too.
func (r *Registry) MarkResult(resource, attribute string, v cty.Value) cty.Value {
	if b := r.schema(resource); b != nil && b.fields[attribute].writeOnly {
		v = cty.NullVal(b.fields[attribute].ty)
	}
	return r.mark(resource, attribute, v, true)
}

func (r *Registry) mark(resource, attribute string, v cty.Value, result bool) cty.Value {
	b := r.schema(resource)
	if b == nil || !b.sensitive || v == cty.NilVal {
		return v
	}
	secret := func(f field, v cty.Value) bool {
		return f.sensitive && (!result || f.marked || !v.IsNull())
	}
	container := func(f field) bool {
		return f.nested != nil && (f.nested.marked || !result && f.nested.sensitive)
	}
	f := b.fields[attribute]
	if secret(f, v) {
		return v.Mark("sensitive")
	}
	if f.nested == nil || !f.nested.sensitive {
		return v
	}
	out, _ := cty.Transform(v, func(path cty.Path, x cty.Value) (cty.Value, error) {
		current := f
		for _, step := range path {
			if current.nested == nil {
				return x, nil
			}
			switch s := step.(type) {
			case cty.GetAttrStep:
				if current.mode == "map" {
					current.mode = "single"
					continue
				}
				current = current.nested.fields[s.Name]
			case cty.IndexStep:
				// Input maps may represent a single nested object before conversion.
				if (current.mode == "single" || current.mode == "group") && s.Key.Type() == cty.String {
					current = current.nested.fields[s.Key.AsString()]
				} else {
					current.mode = "single"
				}
			}
		}
		if secret(current, x) {
			return x.Mark("sensitive"), nil
		}
		if !x.IsKnown() && container(current) {
			// The schema names sensitive children, but an optional block may be absent.
			return marks.Maybe(x, "sensitive"), nil
		}
		return x, nil
	})
	return out
}
