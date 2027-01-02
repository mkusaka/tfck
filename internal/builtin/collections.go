package builtin

import (
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/function"
	s "github.com/zclconf/go-cty/cty/function/stdlib"
	"slices"
)

func collections(m map[string]fn) {
	for n, t := range map[string]typ{"tostring": str, "tobool": boolean, "tonumber": num, "toset": cty.Set(dyn), "tolist": cty.List(dyn), "tomap": cty.Map(dyn)} {
		m[n] = function.New(&function.Spec{Params: []param{flexible()}, Type: func(a []value) (typ, error) {
			v, e := convert.Convert(cty.UnknownVal(a[0].Type()), t)
			if e != nil {
				return cty.NilType, invalid
			}
			return v.Type(), nil
		}, Impl: func(a []value, _ typ) (value, error) {
			v, e := convert.Convert(a[0], t)
			if e != nil {
				return cty.NilVal, invalid
			}
			return NormalizeSetLengths(v), nil
		}})
	}
	for _, name := range []string{"setunion", "setproduct", "convert"} {
		f := m[name]
		m[name] = function.New(&function.Spec{Params: f.Params(), VarParam: f.VarParam(), Type: f.ReturnTypeForValues, Impl: func(a []value, _ typ) (value, error) {
			v, err := f.Call(a)
			if err != nil {
				return v, err
			}
			return NormalizeSetLengths(v), nil
		}})
	}
	for _, name := range []string{"sensitive", "nonsensitive", "issensitive", "ephemeralasnull"} {
		p := flexible()
		p.AllowMarked = true
		m[name] = function.New(&function.Spec{Params: []param{p}, Type: func(a []value) (typ, error) {
			if name == "issensitive" {
				return boolean, nil
			}
			return a[0].Type(), nil
		}, Impl: func(a []value, _ typ) (value, error) {
			v := a[0]
			switch name {
			case "issensitive":
				if !v.HasMark("sensitive") && marks.MayBeMarked(v, "sensitive") {
					return cty.UnknownVal(cty.Bool), nil
				}
				return cty.BoolVal(v.HasMark("sensitive")), nil
			case "sensitive":
				return v.Mark("sensitive"), nil
			case "ephemeralasnull":
				return marks.EphemeralAsNull(v)
			default:
				u, marks := v.Unmark()
				delete(marks, "sensitive")
				return u.WithMarks(marks), nil
			}
		}})
	}
	m["length"] = function.New(&function.Spec{Params: []param{{Name: "value", Type: dyn, AllowUnknown: true, AllowDynamicType: true, AllowMarked: true}}, Type: function.StaticReturnType(num), Impl: func(a []value, _ typ) (value, error) {
		_, marks := a[0].Unmark() // A sensitive element does not make the number of elements sensitive.
		v, _ := a[0].UnmarkDeep()
		t := v.Type()
		n, err := cty.UnknownVal(num), error(nil)
		switch {
		case t.Equals(str):
			n, err = s.Strlen(v)
		case t.IsObjectType():
			n = cty.NumberIntVal(int64(len(t.AttributeTypes())))
		case !t.Equals(dyn):
			n, err = s.Length(v)
		}
		if err != nil {
			return n, err
		}
		return n.WithMarks(marks), nil
	}})
	for _, name := range []string{"alltrue", "anytrue"} {
		m[name] = fixed(boolean, func(a []value) (value, error) {
			all := name == "alltrue"
			ret := cty.BoolVal(all)
			for i := a[0].ElementIterator(); i.Next(); {
				_, v := i.Element()
				if !v.IsKnown() {
					ret = cty.UnknownVal(boolean)
					continue
				}
				b := !v.IsNull() && v.True()
				if b != all {
					return cty.BoolVal(b), nil
				}
			}
			return ret, nil
		}, cty.List(boolean))
	}
	m["one"] = function.New(&function.Spec{Params: []param{arg(dyn)}, Type: func(a []value) (typ, error) {
		t := a[0].Type()
		switch {
		case t.IsSetType() || t.IsListType():
			return t.ElementType(), nil
		case t.IsTupleType():
			switch t.Length() {
			case 0:
				return dyn, nil
			case 1:
				return t.TupleElementType(0), nil
			}
		}
		return cty.NilType, invalid
	}, Impl: func(a []value, t typ) (value, error) {
		l := a[0].Length()
		if !l.IsKnown() {
			return cty.UnknownVal(t), nil
		}
		switch a[0].LengthInt() {
		case 0:
			return cty.NullVal(t), nil
		case 1:
			return a[0].AsValueSlice()[0], nil
		}
		return cty.NilVal, invalid
	}})
	m["sum"] = fixed(num, func(a []value) (value, error) {
		v := a[0]
		t := v.Type()
		if !(t.IsTupleType() || t.IsListType() || t.IsSetType()) || v.LengthInt() == 0 {
			return cty.NilVal, invalid
		}
		ret := cty.Zero
		for i := v.ElementIterator(); i.Next(); {
			_, x := i.Element()
			y, e := convert.Convert(x, num)
			if e != nil || y.IsNull() {
				return cty.NilVal, invalid
			}
			ret = ret.Add(y)
		}
		return ret, nil
	}, dyn)
	m["index"] = fixed(num, func(a []value) (value, error) {
		t := a[0].Type()
		if !(t.IsTupleType() || t.IsListType()) {
			return cty.NilVal, invalid
		}
		for i := a[0].ElementIterator(); i.Next(); {
			k, v := i.Element()
			eq := v.Equals(a[1])
			if !eq.IsKnown() {
				return cty.UnknownVal(num), nil
			}
			if eq.True() {
				return k, nil
			}
		}
		return cty.NilVal, invalid
	}, dyn, dyn)
	marked := func(p param) param { p.AllowMarked = true; return p }
	object := marked(arg(dyn))
	object.AllowUnknown = true
	m["lookup"] = function.New(&function.Spec{Params: []param{object, marked(arg(str))}, VarParam: new(marked(flexible())), Type: lookupType, Impl: func(a []value, t typ) (out value, err error) {
		// Only the selected value and the containers affect the result.
		v, outer := a[0].Unmark()
		k, keyMarks := a[1].Unmark()
		defer func() {
			if err == nil {
				out = out.WithMarks(outer, keyMarks)
			}
		}()
		if v.Type().IsObjectType() {
			if v.Type().HasAttribute(k.AsString()) {
				return v.GetAttr(k.AsString()), nil
			}
		} else if !v.IsKnown() {
			return cty.UnknownVal(t), nil
		} else if v.HasIndex(k).True() {
			return v.Index(k), nil
		}
		if len(a) == 3 {
			return convert.Convert(a[2], t)
		}
		return cty.NilVal, invalid
	}})
	m["coalesce"] = function.New(&function.Spec{VarParam: new(flexible()), Type: func(a []value) (typ, error) {
		types := make([]typ, len(a))
		for i, v := range a {
			types[i] = v.Type()
		}
		t, _ := convert.UnifyUnsafe(types)
		if t == cty.NilType {
			return t, invalid
		}
		return t, nil
	}, Impl: func(a []value, t typ) (value, error) {
		open := slices.ContainsFunc(a, func(v value) bool { return v.Type() == dyn && !v.IsKnown() })
		for _, v := range a {
			if v.IsNull() {
				continue
			}
			if open && v.Type() != str {
				return cty.UnknownVal(t), nil // The type of a later argument decides, for example a set.
			}
			v, e := convert.Convert(v, t)
			if e != nil {
				continue // Terraform takes the next one.
			}
			if !v.IsKnown() && (t == str || !v.Range().DefinitelyNotNull()) {
				if t == dyn {
					return cty.DynamicVal, nil
				}
				return cty.UnknownVal(t).RefineNotNull(), nil // A later argument can win.
			}
			if !v.IsKnown() || !v.RawEquals(cty.StringVal("")) {
				return NormalizeSetLengths(v), nil
			}
		}
		return cty.NilVal, invalid
	}})
	m["transpose"] = fixed(cty.Map(cty.List(str)), func(a []value) (value, error) {
		if !a[0].IsWhollyKnown() {
			return cty.UnknownVal(cty.Map(cty.List(str))), nil
		}
		grouped := map[string][]value{}
		for i := a[0].ElementIterator(); i.Next(); {
			k, v := i.Element()
			if v.IsNull() {
				return cty.NilVal, invalid
			}
			for _, x := range v.AsValueSlice() {
				if x.IsNull() {
					return cty.NilVal, invalid
				}
				grouped[x.AsString()] = append(grouped[x.AsString()], k)
			}
		}
		if len(grouped) == 0 {
			return cty.MapValEmpty(cty.List(str)), nil
		}
		out := map[string]value{}
		for k, v := range grouped {
			out[k] = cty.ListVal(v)
		}
		return cty.MapVal(out), nil
	}, cty.Map(cty.List(str)))
	m["matchkeys"] = function.New(&function.Spec{Params: []param{arg(cty.List(dyn)), arg(cty.List(dyn)), arg(cty.List(dyn))}, Type: func(a []value) (typ, error) { return a[0].Type(), nil }, Impl: func(a []value, t typ) (value, error) {
		if a[0].LengthInt() != a[1].LengthInt() {
			return cty.NilVal, invalid
		}
		if !a[1].IsWhollyKnown() || !a[2].IsWhollyKnown() {
			return cty.UnknownVal(t), nil
		}
		// Normalize before indexing so numeric and string keys can unify.
		if a[2].LengthInt() == 0 {
			return cty.ListValEmpty(t.ElementType()), nil
		}
		keyType, convs := convert.UnifyUnsafe([]typ{a[1].Type(), a[2].Type()})
		if keyType == cty.NilType {
			return cty.NilVal, invalid
		}
		lists := [2]value{a[1], a[2]}
		for i, conv := range convs {
			if conv != nil {
				v, e := conv(a[i+1])
				if e != nil {
					return cty.NilVal, invalid
				}
				lists[i] = v
			}
		}
		keys := cty.NewValueSet(keyType.ElementType())
		for i := lists[1].ElementIterator(); i.Next(); {
			_, v := i.Element()
			keys.Add(v)
		}
		var out []value
		for i := lists[0].ElementIterator(); i.Next(); {
			k, v := i.Element()
			if keys.Has(v) {
				out = append(out, a[0].Index(k))
			}
		}
		if len(out) == 0 {
			return cty.ListValEmpty(t.ElementType()), nil
		}
		return cty.ListVal(out), nil
	}})
}

// NormalizeSetLengths makes uncertain set sizes explicit before HCL splats or
// comprehensions can iterate placeholders as if they were distinct elements.
func NormalizeSetLengths(v cty.Value) cty.Value {
	out, _ := normalizeSets(v)
	return out
}

// normalizeSets returns unchanged parts as they are, because large nested types
// are expensive to build again.
func normalizeSets(v cty.Value) (out cty.Value, changed bool) {
	t := v.Type()
	if t.IsPrimitiveType() || t == cty.DynamicPseudoType || !v.IsKnown() || v.IsNull() {
		return v, false
	}
	u, marks := v.Unmark()
	switch {
	case t.IsSetType():
		if u.Length().IsKnown() {
			if u.IsWhollyKnown() {
				return v, false
			}
			items := u.AsValueSlice() // A single element, which can hold further sets.
			for i := range items {
				var c bool
				items[i], c = normalizeSets(items[i])
				changed = changed || c
			}
			if !changed {
				return v, false
			}
			return cty.SetVal(items).WithMarks(marks), true
		}
		_, allMarks := v.UnmarkDeep()
		return cty.UnknownVal(t).Refine().NotNull().CollectionLengthLowerBound(1).
			CollectionLengthUpperBound(u.LengthInt()).NewValue().WithMarks(marks, allMarks), true
	case t.IsListType(), t.IsTupleType():
		items := u.AsValueSlice()
		for i := range items {
			var c bool
			items[i], c = normalizeSets(items[i])
			changed = changed || c
		}
		if changed && t.IsListType() {
			return cty.ListVal(items).WithMarks(marks), true
		} else if changed {
			return cty.TupleVal(items).WithMarks(marks), true
		}
	case t.IsMapType(), t.IsObjectType():
		items := u.AsValueMap()
		for k := range items {
			var c bool
			items[k], c = normalizeSets(items[k])
			changed = changed || c
		}
		if changed && t.IsMapType() {
			return cty.MapVal(items).WithMarks(marks), true
		} else if changed {
			return cty.ObjectVal(items).WithMarks(marks), true
		}
	}
	return v, false
}

func lookupType(a []value) (typ, error) {
	if len(a) > 3 {
		return cty.NilType, invalid
	}
	t := a[0].Type()
	if t.IsMapType() {
		if len(a) == 3 {
			if _, e := convert.Convert(a[2], t.ElementType()); e != nil {
				return cty.NilType, invalid
			}
		}
		return t.ElementType(), nil
	}
	if t.IsObjectType() {
		key, _ := a[1].Unmark()
		if !key.IsKnown() {
			return dyn, nil
		}
		k := key.AsString()
		if t.HasAttribute(k) {
			return t.AttributeType(k), nil
		}
		if len(a) == 3 {
			return a[2].Type(), nil
		}
	}
	return cty.NilType, invalid
}
