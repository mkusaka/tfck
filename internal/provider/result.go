package provider

import (
	"github.com/zclconf/go-cty/cty"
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
	if out, ok := f.blockResult(v); ok {
		return out
	}
	return f.generalResult(v)
}

func (f field) generalResult(v cty.Value) cty.Value {
	if out, err := convertValue(v, f.ty); err == nil {
		return f.computedNulls(out)
	}
	raw, marks := v.UnmarkDeep()
	if f.nested == nil {
		return cty.UnknownVal(f.ty).WithMarks(marks)
	}
	sparse := f.sparseResult(raw)
	if out, err := convertValue(sparse, f.ty); err == nil && (out.IsKnown() || !sparse.IsKnown()) {
		sparse = out // A set with unknown elements would lose their known parts.
	}
	return f.computedNulls(sparse).WithMarks(marks)
}

// blockResult builds the result of nested blocks in one pass, without trying
// conversions of incomplete objects first. It leaves unusual values, such as
// marked ones, to the general steps, which give the same result.
func (f field) blockResult(v cty.Value) (out cty.Value, ok bool) {
	switch {
	case f.dynamic || v == cty.NilVal || v.IsMarked() || f.mode == "map":
		return v, false
	case f.nested == nil || !v.IsKnown() || v.IsNull():
		out, err := convertValue(v, f.ty)
		if err != nil {
			return v, false
		}
		if f.computed && out.IsNull() {
			out = cty.UnknownVal(f.ty)
		}
		return out, true
	}
	t := v.Type()
	if f.mode == "single" || f.mode == "group" {
		if t.IsObjectType() {
			return f.nested.objectResult(v)
		}
		if !t.IsTupleType() {
			return v, false
		}
		switch v.LengthInt() {
		case 0:
			return f.absent(), !f.computed
		case 1:
			return f.blockResult(v.Index(cty.Zero))
		}
		return cty.UnknownVal(f.ty), true // Reported as too many blocks.
	}
	if !t.IsTupleType() {
		return v, false
	}
	items := v.AsValueSlice()
	if len(items) == 0 {
		if f.mode == "set" {
			return cty.SetValEmpty(f.nested.ty), true
		}
		return cty.ListValEmpty(f.nested.ty), true
	}
	var known []cty.Value
	for i, item := range items {
		if item.IsMarked() {
			return v, false
		} else if item.IsKnown() && !item.IsNull() && item.Type().IsObjectType() {
			items[i], ok = f.nested.objectResult(item)
		} else {
			items[i], ok = convertElements(item, f.nested.ty)
		}
		if !ok {
			return v, false
		}
		if f.mode == "set" && items[i].IsWhollyKnown() {
			known = append(known, items[i])
		}
	}
	if f.mode != "set" {
		return cty.ListVal(items), true
	}
	if unknown := len(items) - len(known); unknown > 0 && len(items) > 1 {
		// Unknown elements can be equal, so only the bounds of the size are
		// known. Comparing them with each other would be the slowest part.
		if len(known) > 1 {
			unknown += cty.SetVal(known).LengthInt()
		} else {
			unknown += len(known)
		}
		return cty.UnknownVal(f.ty).Refine().NotNull().CollectionLengthLowerBound(1).CollectionLengthUpperBound(unknown).NewValue(), true
	}
	return cty.SetVal(items), true
}

func (b *block) objectResult(v cty.Value) (cty.Value, bool) {
	given := v.AsValueMap()
	attrs := make(map[string]cty.Value, len(b.fields))
	for name, child := range b.fields {
		item, ok := given[name]
		switch {
		case ok:
			if item, ok = child.blockResult(item); !ok {
				return v, false
			}
		case child.computed:
			item = cty.UnknownVal(child.ty)
		default:
			item = child.absent()
		}
		attrs[name] = item
	}
	return cty.ObjectVal(attrs), true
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
	if !f.fills {
		return v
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
		if out, err := convertValue(v, f.ty); err == nil {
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
	case t.IsObjectType() && f.mode == "map":
		f.mode = "single"
		items := v.AsValueMap()
		for key, item := range items {
			items[key] = f.withoutWriteOnly(item)
		}
		return cty.ObjectVal(items)
	case t.IsObjectType():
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
