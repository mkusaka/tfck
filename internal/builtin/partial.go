package builtin

import (
	"math"
	"slices"

	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// hopeless has checks for calls with an unknown argument, which are otherwise
// not evaluated. A check reports an error only if the known arguments or the
// types make the call fail for every value of the unknown ones.
var hopeless = map[string]func(f fn, a []value) error{
	"concat": func(_ fn, a []value) error {
		for i := range a {
			if !sequence(a[i].Type()) {
				return function.NewArgError(i, invalid)
			}
		}
		return nil
	},
	"index":          firstIs(sequence),
	"contains":       firstIs(elements),
	"flatten":        firstIs(elements),
	"sum":            firstIs(elements),
	"templatefile":   templateVariables,
	"templatestring": templateVariables,

	"chunklist": whole(1, 0, math.MaxInt64),
	"indent":    whole(0, 0, math.MaxInt64),
	"parseint":  whole(1, 2, 62),
	"slice": func(f fn, a []value) error {
		for i := 1; i < 3; i++ {
			if err := whole(i, 0, math.MaxInt64)(f, a); err != nil {
				return err
			}
		}
		start, ok := settled(a[1])
		end, both := settled(a[2])
		if ok && both && start.GreaterThan(end).True() {
			return function.NewArgError(1, invalid)
		}
		return nil
	},

	"timeadd":          separately(cty.StringVal("2000-01-01T00:00:00Z"), cty.StringVal("0s")),
	"timecmp":          separately(cty.StringVal("2000-01-01T00:00:00Z"), cty.StringVal("2000-01-01T00:00:00Z")),
	"formatdate":       separately(cty.StringVal("YYYY"), cty.StringVal("2000-01-01T00:00:00Z")),
	"textencodebase64": separately(cty.StringVal(""), cty.StringVal("UTF-8")),
	"textdecodebase64": separately(cty.StringVal(""), cty.StringVal("ISO-8859-1")), // It decodes any bytes.
	"uuidv5":           separately(cty.StringVal("dns"), cty.StringVal("")),
	"cidrhost":         separately(cty.StringVal("::/0"), cty.Zero),

	// The largest network has room for what fits in any other, and the number 0
	// fits in each.
	"cidrsubnet": func(f fn, a []value) error {
		args := []value{cty.StringVal("::/0"), cty.Zero, cty.Zero}
		for i := range args {
			if v, ok := settled(a[i]); ok {
				args[i] = v
			}
		}
		if _, ok := settled(a[1]); !ok {
			args[2] = cty.Zero
		}
		_, err := f.Call(args)
		return err
	},
	// Without the unknown sizes, the others need less room.
	"cidrsubnets": func(f fn, a []value) error {
		args := []value{cty.StringVal("8000::/1")}
		for i := range a {
			if v, ok := settled(a[i]); ok && i == 0 {
				args[0] = v
			} else if ok {
				args = append(args, v)
			}
		}
		_, err := f.Call(args)
		return err
	},
}

// partial adds the check for hopeless calls to a function. The result is that
// of the function in all other cases.
func partial(name string, f fn) fn {
	check := hopeless[name]
	if check == nil {
		return f
	}
	open := func(p param) param {
		p.AllowUnknown, p.AllowDynamicType, p.AllowMarked = true, true, true
		return p
	}
	spec := &function.Spec{Type: func(a []value) (typ, error) {
		if slices.ContainsFunc(a, func(v value) bool { _, ok := settled(v); return !ok }) {
			if err := check(f, a); err != nil {
				return cty.NilType, err
			}
		}
		return f.ReturnTypeForValues(a)
	}, Impl: func(a []value, _ typ) (value, error) { return f.Call(a) }}
	for _, p := range f.Params() {
		spec.Params = append(spec.Params, open(p))
	}
	if p := f.VarParam(); p != nil {
		spec.VarParam = new(open(*p))
	}
	return function.New(spec)
}

// settled returns a value without its marks if it is known.
func settled(v value) (value, bool) {
	v, _ = v.Unmark()
	return v, v.IsKnown()
}

func sequence(t typ) bool { return t == dyn || t.IsListType() || t.IsTupleType() }
func elements(t typ) bool { return sequence(t) || t.IsSetType() }

func firstIs(accepted func(typ) bool) func(fn, []value) error {
	return func(_ fn, a []value) error {
		if !accepted(a[0].Type()) {
			return function.NewArgError(0, invalid)
		}
		return nil
	}
}

func templateVariables(_ fn, a []value) error {
	if t := a[1].Type(); t != dyn && !t.IsObjectType() && !t.IsMapType() {
		return function.NewArgError(1, invalid)
	}
	return nil
}

// whole checks an argument that has to be an integer within a range.
func whole(i int, low, high int64) func(fn, []value) error {
	return func(_ fn, a []value) error {
		v, ok := settled(a[i])
		if !ok {
			return nil
		}
		if n, _ := v.AsBigFloat().Int64(); !v.AsBigFloat().IsInt() || n < low || n > high {
			return function.NewArgError(i, invalid)
		}
		return nil
	}
}

// separately checks each known argument next to valid others. It is for
// functions that accept or reject an argument regardless of the others.
func separately(valid ...value) func(fn, []value) error {
	return func(f fn, a []value) error {
		for i := range valid {
			args := slices.Clone(valid)
			args[i], _ = settled(a[i])
			if _, err := f.Call(args); err != nil {
				return function.NewArgError(i, invalid)
			}
		}
		return nil
	}
}
