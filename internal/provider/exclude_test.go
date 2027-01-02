package provider

import "testing"

func TestExcludes(t *testing.T) {
	arn := Constraint{Kind: "format", Pattern: "ARN"}
	for _, tc := range []struct {
		has   Constraint
		wants Constraint
		want  bool
	}{
		{Constraint{Kind: "regex", Pattern: `^[\w+=,.@-]*$`}, arn, true},
		{Constraint{Kind: "regex", Pattern: `^$|(?:^[a-z]+$)`}, arn, true},
		{Constraint{Kind: "regex", Pattern: `^([a-z]+-)?[0-9]{2,4}$`}, arn, true},
		{Constraint{Kind: "regex", Pattern: `^[\w+=,.@:-]*$`}, arn, false},
		{Constraint{Kind: "regex", Pattern: `^[+-Z]*$`}, arn, false}, // The range contains the colon.
		{Constraint{Kind: "regex", Pattern: `^[^/]*$`}, arn, false},
		{Constraint{Kind: "regex", Pattern: `^.*$`}, arn, false},
		{Constraint{Kind: "regex", Pattern: `[a-z]+`}, arn, false}, // Only a part of the text.
		{Constraint{Kind: "regex", Pattern: `^[a-z]+`}, arn, false},
		{Constraint{Kind: "regex", Pattern: `^a|b$`}, arn, false},
		{Constraint{Kind: "regex", Pattern: `^[a-z]+$`}, Constraint{Kind: "format", Pattern: "JSON"}, false},
		{Constraint{Kind: "regex", Pattern: `^[a-z:]+$`}, Constraint{Kind: "format", Pattern: "CIDR block"}, true},
		{Constraint{Kind: "regex", Pattern: `^[a-z-]+$`}, Constraint{Kind: "regex", Pattern: `^/?a/[^/]+/?$`}, true},
		{Constraint{Kind: "regex", Pattern: `^[a-z-]+$`}, Constraint{Kind: "regex", Pattern: `^$|(?:^(?i)a/(b+/)+$)`}, true},
		{Constraint{Kind: "regex", Pattern: `^[a-z-]+$`}, Constraint{Kind: "regex", Pattern: `^(a/b|a)$`}, false},
		{Constraint{Kind: "regex", Pattern: `^[a-z-]+$`}, Constraint{Kind: "regex", Pattern: `^(a/b|c/)$`}, true},
		{Constraint{Kind: "regex", Pattern: `^[a-z/]+$`}, Constraint{Kind: "regex", Pattern: `^a/b$`}, false},
		{Constraint{Kind: "regex", Pattern: `^[a-z-]+$`}, Constraint{Kind: "regex", Pattern: `^(a/)?b$`}, false},
		{Constraint{Kind: "regex", Pattern: `^/?a/[^/]+/b/[^/]+/?$`}, Constraint{Kind: "regex", Pattern: `^/?a/[^/]+/?$`}, true},
		{Constraint{Kind: "regex", Pattern: `^/?a/[^/]+/b/[^/]+/?$`}, Constraint{Kind: "regex", Pattern: `^$|(?:^(?i)/?A/[^/]+/c/[^/]+/?$)`}, true},
		{Constraint{Kind: "regex", Pattern: `^/?a/[^/]+/b/[^/]+/?$`}, Constraint{Kind: "regex", Pattern: `^$|(?:^(?i)/?A/[^/]+/B/[^/]+/?$)`}, false},
		{Constraint{Kind: "regex", Pattern: `^/?a/[^/]+/b/[^/]+/?$`}, Constraint{Kind: "regex", Pattern: `^/?a/[^/]+/[^/]+/c/?$`}, false},
		{Constraint{Kind: "regex", Pattern: `^/?a/[^/]+/b/?$`}, Constraint{Kind: "regex", Pattern: `^.+/b/?$`}, false},
		{Constraint{Kind: "regex", Pattern: `^/?a/b/?$`}, Constraint{Kind: "regex", Pattern: `^/?a(/b)?/?$`}, false},
		{Constraint{Kind: "enum", Values: []string{"a", "b"}}, Constraint{Kind: "enum", Values: []string{"c"}}, true},
		{Constraint{Kind: "enum", Values: []string{"a", "b"}}, Constraint{Kind: "enum", Values: []string{"B"}, IgnoreCase: true}, false},
		{Constraint{Kind: "length_range", Min: 1, Max: 4}, arn, false},
		{Constraint{Kind: "conflicts_with", Fields: []string{"x"}}, arn, false},
	} {
		if _, _, got := Excludes([]Constraint{tc.has}, []Constraint{tc.wants}); got != tc.want {
			t.Errorf("%+v against %+v: %v", tc.has, tc.wants, got)
		}
	}
}
