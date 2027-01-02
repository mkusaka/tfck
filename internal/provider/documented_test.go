package provider

import (
	"sync"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"

	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/zclconf/go-cty/cty"
)

func TestDocumentedConstraint(t *testing.T) {
	for _, tc := range []struct {
		ty         cty.Type
		text, want string
	}{
		{cty.String, `The mode. Possible values: ["FAST", "SLOW"]`, `one of "FAST", "SLOW"`},
		{cty.String, `The only type. Possible values: ["ISCSI"]`, `one of "ISCSI"`},
		{cty.String, "Status. Valid values: `on`, `off` or `auto`.", `one of "on", "off", "auto"`},
		{cty.String, "Valid values are HOURLY, DAILY, and CUSTOM_SCHEDULE.", `one of "HOURLY", "DAILY", "CUSTOM_SCHEDULE"`},
		{cty.String, "Possible values include: `a`, `b`.", ""},
		{cty.String, "Valid values: `a`, `b` and any custom name.", ""},
		{cty.String, "Valid values: `a`, `b`, etc.", ""},
		{cty.String, "Valid values: `a`, `b`. For clusters, valid values: `c`, `d`.", ""},
		{cty.Number, `Possible values: ["1", "2"]`, ""},
		{cty.Number, "The port. Value must be between 1 and 65535, inclusive.", "integer between 1 and 65535"},
		{cty.Number, "Dimensions. Must be between 1 and 65,535.", "integer between 1 and 65535"},
		{cty.Number, "Must be between `-100` and `100`", "integer between -100 and 100"},
		{cty.Number, "Must be between 0 and 1.5.", ""},
		{cty.Number, "The timeout in seconds, between 1 and 24 hours.", ""},
		{cty.Number, "Must be between 10 and 100, or 0 to disable it.", ""},
		{cty.Number, "Between 0 and 20. For larger instances, from 0 to 200.", ""},
		{cty.Number, "Mode bits between 0000 and 0777.", ""},
		{cty.Number, "Between 0 and 10, exclusive.", ""},
		{cty.Number, "Between 1 and 5. For clusters, between 1 and 9.", ""},
		{cty.String, "A name between 1 and 63.", ""},
	} {
		got := ""
		if c := documentedConstraint(tc.ty, tc.text); c != nil {
			got = c.Expectation("x")
		}
		if got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.text, got, tc.want)
		}
	}
}

// checkDocumentedText is part of FuzzConstraint.
func checkDocumentedText(t *testing.T, text string) {
	if c := documentedConstraint(cty.Number, text); c != nil && c.Min >= c.Max {
		t.Fatal("empty range", c)
	}
	if c := documentedConstraint(cty.String, text); c != nil && len(c.Values) == 0 {
		t.Fatal("empty list")
	}
}

// The schema has neither the length of a list of texts nor integers.
func TestItemCountsAndIntegers(t *testing.T) {
	b := mustCompile(t, &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"items": {AttributeType: cty.List(cty.String), Optional: true},
		"size":  {AttributeType: cty.Number, Optional: true},
	}})
	r := &Registry{types: map[string]*block{"example": b}, sourced: new(sync.Map), source: map[string]source.Facts{qualifiedResource("example"): {
		Integers: []string{"size"},
		Limits:   map[string][]source.Limit{"items": {{Kind: "item_count", Min: 1, Max: 2}}},
	}}}
	s, n := cty.StringVal("x"), cty.NumberIntVal
	for _, tc := range []struct {
		name  string
		value cty.Value
		want  string
	}{
		{"items", cty.EmptyTupleVal, "1 to 2 items, 0 items"},
		{"items", cty.TupleVal([]cty.Value{s, s, s}), "1 to 2 items, 3 items"},
		{"items", cty.TupleVal([]cty.Value{s, cty.UnknownVal(cty.String)}), ""},
		{"items", cty.UnknownVal(cty.List(cty.String)), ""},
		{"items", cty.NullVal(cty.List(cty.String)), ""},
		{"size", cty.NumberFloatVal(1.5), "whole number, 1.5"},
		{"size", n(-3), ""},
		{"size", cty.StringVal("2"), ""},
	} {
		got := ""
		for _, d := range r.ValidateBlocks(t.Context(), "example", map[string]cty.Value{tc.name: tc.value}, nil) {
			got += d.Expected + ", " + d.Actual
		}
		if got != tc.want {
			t.Errorf("%s = %#v: got %q, want %q", tc.name, tc.value, got, tc.want)
		}
	}
}

func TestDocumentedPermits(t *testing.T) {
	s, n := cty.StringVal, cty.NumberIntVal
	enum := Constraint{Kind: "enum", Values: []string{"Ab"}}
	fold := Constraint{Kind: "enum", Values: []string{"Ab", "c"}, IgnoreCase: true}
	between := Constraint{Kind: "integer_range", Min: 2, Max: 4}
	length := Constraint{Kind: "length_range", Min: 2, Max: 3}
	re := mustCompile(t, &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"a": {AttributeType: cty.String, Optional: true}}}).limited("", map[string][]source.Limit{"a": {{Kind: "regex", Pattern: "^a"}}}).fields["a"].limits[0]
	for _, tc := range []struct {
		c    Constraint
		v    cty.Value
		want bool
	}{
		{enum, s("Ab"), true}, {enum, s("ab"), true}, {enum, s(""), true}, {enum, s("ac"), false}, {fold, s("aB"), true}, {fold, s("C"), true}, {fold, s("d"), false},
		{between, n(1), false}, {between, n(2), true}, {between, n(4), true}, {between, n(5), false}, {between, cty.NumberFloatVal(2.5), true}, {between, cty.NumberFloatVal(4.5), false},
		{length, s("a"), false}, {length, s("ab"), true}, {length, s("abcd"), false}, {length, s(""), true},
		{re, s("ab"), true}, {re, s("ba"), false}, {re, s(""), true},
		// A value of another type is judged elsewhere.
		{enum, n(1), true}, {between, s("1"), true}, {length, n(1), true}, {re, n(1), true}, {Constraint{Kind: "regex"}, s("x"), true},
	} {
		if got := tc.c.Permits(tc.v); got != tc.want {
			t.Errorf("%s permits %#v = %v", tc.c.Kind, tc.v, got)
		}
	}
	if documentedConstraint(cty.Number, "Between 5 and 5.") != nil || documentedConstraint(cty.Number, "Between 1 and 99999999999999999999.") != nil {
		t.Fatal("not a range")
	}
}
