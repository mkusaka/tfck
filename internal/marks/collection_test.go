package marks

import (
	"testing"

	"github.com/zclconf/go-cty/cty"
)

var (
	secret = cty.StringVal("x").Mark("sensitive")
	maybe  = Maybe(cty.StringVal("x"), "sensitive")
	list   = cty.UnknownVal(cty.List(cty.String))
)

func TestStatusOfContainers(t *testing.T) {
	object := cty.Object(map[string]cty.Type{"a": cty.String})
	for _, tc := range []struct {
		v    cty.Value
		want string
	}{
		{cty.StringVal("x"), ""},
		{secret, "error"},
		{maybe, "deferred"},
		{cty.ListVal([]cty.Value{cty.StringVal("a"), secret}), "error"},
		{cty.ListVal([]cty.Value{cty.StringVal("a"), secret}).Mark("other"), "error"},
		{cty.MapVal(map[string]cty.Value{"a": maybe}).Mark("sensitive"), "error"},
		{cty.ObjectVal(map[string]cty.Value{"a": maybe}), "deferred"},
		{cty.NullVal(object), ""},
		{cty.NullVal(cty.List(cty.String)), ""},
		{cty.UnknownVal(object), ""},
	} {
		if got := Status(tc.v, "sensitive"); got != tc.want {
			t.Errorf("Status(%#v) = %q, want %q", tc.v, got, tc.want)
		}
		if got := HasPayload(tc.v); got && tc.want == "" {
			t.Errorf("HasPayload(%#v)", tc.v)
		}
	}
}

// A definite mark of an element stays definite while the layout of the
// collection is intact. Once it is lost, the mark is only possible.
func TestElementMarks(t *testing.T) {
	strs := cty.List(cty.String)
	holder := func(v cty.Value) cty.Value { return cty.ObjectVal(map[string]cty.Value{"l": v}) }
	pair := cty.TupleVal([]cty.Value{secret})
	intact := WithElement(list, secret)
	for name, tc := range map[string]struct {
		v    cty.Value
		want string
	}{
		"unmarked sample":  {WithElement(list, cty.StringVal("a")), ""},
		"primitive":        {intact, "error"},
		"tuple":            {WithElement(cty.UnknownVal(cty.List(pair.Type())), pair), "error"},
		"object":           {WithElement(cty.UnknownVal(cty.List(holder(secret).Type())), holder(secret)), "error"},
		"unknown list":     {WithElement(cty.UnknownVal(cty.List(strs)), cty.UnknownVal(strs).Mark("sensitive")), "error"},
		"known list":       {WithElement(cty.UnknownVal(cty.List(holder(cty.ListValEmpty(cty.String)).Type())), holder(cty.ListVal([]cty.Value{secret}))), "deferred"},
		"known value":      {WithElement(cty.ListValEmpty(cty.String), secret), "deferred"},
		"not a collection": {WithElement(cty.UnknownVal(cty.String), secret), "deferred"},
		"other type":       {WithElement(cty.UnknownVal(cty.List(cty.Number)), secret), "deferred"},
		"retyped":          {cty.UnknownVal(cty.List(cty.Number)).WithSameMarks(intact), "deferred"},
		"became known":     {cty.ListValEmpty(cty.String).WithSameMarks(intact), "deferred"},
		"became primitive": {cty.UnknownVal(cty.String).WithSameMarks(intact), "deferred"},
		"two samples":      {intact.WithSameMarks(WithElement(list, cty.StringVal("y").Mark("ephemeral"))), "deferred"},
		"uncertain":        {Uncertain(intact), "deferred"},
		"uncertain nested": {Uncertain(cty.TupleVal([]cty.Value{intact})), "deferred"},
	} {
		if got := Status(tc.v, "sensitive"); got != tc.want {
			t.Errorf("%s: Status = %q, want %q", name, got, tc.want)
		}
	}

	// Without a representative to carry it, the possible mark is on the value.
	for _, v := range []cty.Value{cty.ListValEmpty(cty.String), cty.UnknownVal(cty.List(cty.Number))} {
		if !MayBeMarked(WithElement(v, secret), "sensitive") {
			t.Errorf("%#v is not possibly sensitive", v)
		}
	}
}

// The representative keeps the definite mark and gains no other one.
func TestSplitSample(t *testing.T) {
	strs := cty.UnknownVal(cty.List(cty.String)).Mark("sensitive")
	for sample, want := range map[*cty.Value]cty.Value{
		&secret: cty.UnknownVal(cty.String).Mark("sensitive"),
		&strs:   strs,
	} {
		_, got := Split(WithElement(cty.UnknownVal(cty.List(want.Type())), *sample))
		if !got.RawEquals(want) {
			t.Errorf("sample of %#v = %#v, want %#v", *sample, got, want)
		}
	}
}

// Two representatives cannot both survive, so neither does.
func TestSplitTwoSamples(t *testing.T) {
	other := WithElement(list, cty.StringVal("y").Mark("ephemeral"))
	v, item := Split(WithElement(list, secret).WithSameMarks(other))
	if item != cty.NilVal || !MayBeMarked(v, "sensitive") || !MayBeMarked(v, "ephemeral") {
		t.Errorf("Split = %#v, %#v", v, item)
	}
}

func TestSetConversion(t *testing.T) {
	set := cty.UnknownVal(cty.Set(cty.String))
	for _, tc := range []struct {
		sample cty.Value
		want   string
	}{{secret, "error"}, {maybe, "deferred"}} {
		got := SetConversion(set, WithElement(list, tc.sample))
		outer, item := Split(got)
		if item != cty.NilVal || Status(outer, "sensitive") != tc.want || Status(outer, "ephemeral") != "" {
			t.Errorf("set of %#v = %#v", tc.sample, got)
		}
	}
	marked := WithElement(set, secret)
	if got := SetConversion(marked, list); !got.RawEquals(marked) {
		t.Errorf("unmarked source = %#v", got)
	}
	// Only sets take over the marks of their elements.
	if got := SetConversion(list, WithElement(list, secret)); !got.RawEquals(list) {
		t.Errorf("list = %#v", got)
	}
}
