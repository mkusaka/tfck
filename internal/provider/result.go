package provider

import (
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// ResultValue preserves configured fields and treats omitted computed fields as
// unknown. An explicit null is the same as an omitted argument to a provider.
func (r *Registry) ResultValue(resource, attribute string, v cty.Value) cty.Value {
	b := r.schema(resource)
	if b == nil {
		return v
	}
	f, ok := b.fields[attribute]
	if !ok {
		return v
	}
	v = f.withoutWriteOnly(v)
	if out, err := convert.Convert(v, f.ty); err == nil {
		return f.computedNulls(out)
	}
	raw, marks := v.UnmarkDeep()
	if f.nested == nil {
		return cty.UnknownVal(f.ty).WithMarks(marks)
	}
	sparse := f.sparseResult(raw)
	if out, err := convert.Convert(sparse, f.ty); err == nil && (out.IsKnown() || !sparse.IsKnown()) {
		sparse = out // A set with unknown elements would lose their known parts.
	}
	return f.computedNulls(sparse).WithMarks(marks)
}

func (f field) computedNulls(v cty.Value) cty.Value {
	replace := func(f field, v cty.Value) cty.Value {
		if f.computed && v.IsNull() {
			return cty.UnknownVal(v.Type()).WithSameMarks(v)
		}
		return v
	}
	if f.nested == nil {
		return replace(f, v)
	}
	out, err := cty.Transform(v, func(path cty.Path, v cty.Value) (cty.Value, error) {
		at := f
		for _, step := range path {
			name, ok := step.(cty.GetAttrStep)
			if !ok {
				continue // An element has the same fields as its collection.
			}
			if at.nested == nil {
				return v, nil
			}
			if at, ok = at.nested.fields[name.Name]; !ok {
				return v, nil
			}
		}
		if len(path) > 0 {
			if _, element := path[len(path)-1].(cty.IndexStep); element {
				return v, nil
			}
		}
		return replace(at, v), nil
	})
	if err != nil {
		return cty.UnknownVal(v.Type()).WithSameMarks(v)
	}
	return out
}

// absent is the value of an omitted field: null, or an empty list of blocks.
func (f field) absent() cty.Value {
	switch t := f.ty; {
	case !f.isBlock:
	case t.IsListType():
		return cty.ListValEmpty(t.ElementType())
	case t.IsSetType():
		return cty.SetValEmpty(t.ElementType())
	case t.IsMapType():
		return cty.MapValEmpty(t.ElementType())
	case f.mode != "single":
		return cty.UnknownVal(t)
	}
	return cty.NullVal(f.ty)
}

func (f field) sparseResult(v cty.Value) cty.Value {
	if f.nested == nil {
		if out, err := convert.Convert(v, f.ty); err == nil {
			return out
		}
		return v
	}
	if !v.IsKnown() || v.IsNull() {
		return v
	}
	// Block evaluation builds tuples and objects; keep typed collections intact.
	if v.Type().IsTupleType() && (f.mode == "single" || f.mode == "group") {
		switch v.LengthInt() {
		case 0:
			return f.absent()
		case 1:
			return f.sparseResult(v.Index(cty.Zero))
		}
		return cty.UnknownVal(f.ty) // Reported as too many blocks.
	}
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
			} else {
				attrs[name] = child.absent()
			}
		}
	}
	return cty.ObjectVal(attrs)
}

// withoutWriteOnly replaces write-only values, which a result never contains.
// Otherwise their marks would spread to the block around them.
func (f field) withoutWriteOnly(v cty.Value) cty.Value {
	if f.writeOnly {
		return cty.NullVal(f.ty)
	}
	if f.nested == nil || !f.nested.sensitive || v == cty.NilVal || v.IsMarked() || !v.IsKnown() || v.IsNull() {
		return v
	}
	switch t := v.Type(); {
	case t.IsTupleType():
		items := v.AsValueSlice()
		for i := range items {
			items[i] = f.withoutWriteOnly(items[i])
		}
		return cty.TupleVal(items)
	case t.IsObjectType() && f.mode != "map":
		attrs := v.AsValueMap()
		for name, item := range attrs {
			if child, ok := f.nested.fields[name]; ok {
				attrs[name] = child.withoutWriteOnly(item)
			}
		}
		return cty.ObjectVal(attrs)
	}
	return v
}
