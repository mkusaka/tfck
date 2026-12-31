// Package marks keeps abstract collection payload marks separate from marks on
// the collection itself. Both kinds still participate in cty's redaction checks.
package marks

import "github.com/zclconf/go-cty/cty"

type possible string
type element struct{ sample cty.Value }

func Maybe(v cty.Value, kind string) cty.Value { return v.Mark(possible(kind)) }

func MayBeMarked(v cty.Value, kind string) bool { return v.HasMark(possible(kind)) }

// Status reports whether a kind is definite or only possible, including payloads.
func Status(v cty.Value, kind string) string {
	severity := ""
	found := markedValues(v, func(x cty.Value) bool {
		outer, item := Split(x)
		if outer.HasMark(kind) {
			return true
		}
		if MayBeMarked(outer, kind) {
			severity = "deferred"
		}
		if item != cty.NilVal {
			switch Status(item, kind) {
			case "error":
				return true
			case "deferred":
				severity = "deferred"
			}
		}
		return false
	})
	if found {
		return "error"
	}
	return severity
}

// markedValues visits every marked value until visit returns true. Most values
// carry no marks, so unlike cty.DeepValues it builds no paths or iterators for
// attributes.
func markedValues(v cty.Value, visit func(cty.Value) bool) bool {
	if v.IsMarked() {
		if visit(v) {
			return true
		}
		v, _ = v.Unmark()
	}
	t := v.Type()
	if t.IsPrimitiveType() || !v.IsKnown() || v.IsNull() {
		return false
	}
	switch {
	case t.IsObjectType():
		for name := range t.AttributeTypes() {
			if markedValues(v.GetAttr(name), visit) {
				return true
			}
		}
	case t.IsSetType():
		// Element marks belong to the set itself.
	case v.CanIterateElements():
		for it := v.ElementIterator(); it.Next(); {
			if _, item := it.Element(); markedValues(item, visit) {
				return true
			}
		}
	}
	return false
}

// IsPayload identifies marks that cannot establish a mark on instance keys.
func IsPayload(mark any) bool {
	switch mark.(type) {
	case *element, possible:
		return true
	}
	return false
}

func HasPayload(v cty.Value) bool {
	return markedValues(v, func(x cty.Value) bool {
		for mark := range x.Marks() {
			if IsPayload(mark) {
				return true
			}
		}
		return false
	})
}

// WithElement records mark locations, not representative values. A value from
// one symbolic instance must not decide a filter or an index for another.
func WithElement(v, sample cty.Value) cty.Value {
	if !sample.ContainsMarked() {
		return v
	}
	if v.IsKnown() || !v.Type().IsCollectionType() || !v.Type().ElementType().Equals(sample.Type()) {
		return WithPossible(v, sample)
	}
	shape, _ := cty.Transform(sample, func(_ cty.Path, x cty.Value) (cty.Value, error) {
		t := x.Type()
		if t.IsObjectType() || t.IsTupleType() {
			return x, nil
		}
		if t.IsCollectionType() && x.IsKnown() {
			_, outer := x.Unmark()
			// shortcut: heterogeneous nested collections retain redaction but
			// not individual mark paths; preserve paths if needed for projections.
			return WithPossible(cty.UnknownVal(t).WithMarks(outer), x), nil
		}
		return cty.UnknownVal(t).WithSameMarks(x), nil
	})
	return v.Mark(&element{shape})
}

// Split removes element marks from the collection and returns a representative
// when its layout has survived intact.
func Split(v cty.Value) (cty.Value, cty.Value) {
	raw, outer := v.Unmark()
	sample := cty.NilVal
	for mark := range outer {
		if item, ok := mark.(*element); ok {
			delete(outer, mark)
			if sample == cty.NilVal && !raw.IsKnown() && raw.Type().IsCollectionType() && raw.Type().ElementType().Equals(item.sample.Type()) {
				sample = item.sample
			} else {
				raw = WithPossible(raw, item.sample)
			}
		}
	}
	if raw.IsMarked() && sample != cty.NilVal {
		raw, sample = WithPossible(raw, sample), cty.NilVal
	}
	return raw.WithMarks(outer), sample
}

// WithPossible preserves redaction when an operation loses a mark's location.
func WithPossible(v, from cty.Value) cty.Value {
	for _, kind := range []string{"sensitive", "ephemeral"} {
		if Status(from, kind) != "" {
			v = Maybe(v, kind)
		}
	}
	return v
}

// SetConversion follows cty's rule that set element marks belong to the set.
func SetConversion(v, from cty.Value) cty.Value {
	_, item := Split(from)
	if item == cty.NilVal || !v.Type().IsSetType() {
		return v
	}
	outer, _ := Split(v)
	for _, kind := range []string{"sensitive", "ephemeral"} {
		switch Status(item, kind) {
		case "error":
			outer = outer.Mark(kind)
		case "deferred":
			outer = Maybe(outer, kind)
		}
	}
	return outer
}

func EphemeralAsNull(v cty.Value) (cty.Value, error) {
	return cty.Transform(v, func(_ cty.Path, x cty.Value) (cty.Value, error) {
		if x.HasMark("ephemeral") {
			return cty.NullVal(x.Type()), nil
		}
		if outer, item := Split(x); item != cty.NilVal {
			item, err := EphemeralAsNull(item)
			return WithElement(outer, item), err
		}
		return x, nil
	})
}

func Uncertain(v cty.Value) cty.Value {
	out, _ := cty.Transform(v, func(_ cty.Path, x cty.Value) (cty.Value, error) {
		raw, outer := x.Unmark()
		for mark := range outer {
			if item, ok := mark.(*element); ok {
				delete(outer, mark)
				raw = WithPossible(raw, item.sample)
			}
		}
		return raw.WithMarks(outer), nil
	})
	return out
}
