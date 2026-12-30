package provider

import (
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// ResultValue preserves configured fields and treats omitted computed fields as unknown.
func (r *Registry) ResultValue(resource, attribute string, v cty.Value) cty.Value {
	b := r.schema(resource)
	if b == nil {
		return v
	}
	f, ok := b.fields[attribute]
	if !ok {
		return v
	}
	if out, err := convert.Convert(v, f.ty); err == nil {
		return out
	}
	raw, marks := v.UnmarkDeep()
	if f.nested == nil {
		return cty.UnknownVal(f.ty).WithMarks(marks)
	}
	return f.sparseResult(raw).WithMarks(marks)
}

func (f field) sparseResult(v cty.Value) cty.Value {
	if f.nested == nil || !v.IsKnown() || v.IsNull() {
		return v
	}
	// Block evaluation builds tuples and objects; keep typed collections intact.
	if v.Type().IsTupleType() && f.mode != "map" {
		f.mode = "single"
		items := v.AsValueSlice()
		for i, item := range items {
			items[i] = f.sparseResult(item)
		}
		return cty.TupleVal(items)
	}
	if !v.Type().IsObjectType() {
		return v
	}
	attrs := v.AsValueMap()
	switch f.mode {
	case "map":
		f.mode = "single"
		for name, item := range attrs {
			attrs[name] = f.sparseResult(item)
		}
	case "single", "group":
		if attrs == nil {
			attrs = map[string]cty.Value{}
		}
		for name, child := range f.nested.fields {
			if item, ok := attrs[name]; ok {
				attrs[name] = child.sparseResult(item)
			} else if child.computed {
				attrs[name] = cty.UnknownVal(child.ty)
			}
		}
	}
	return cty.ObjectVal(attrs)
}
