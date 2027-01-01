package analysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// What Terraform 1.15.0 accepts for count and for_each.
func TestExpansionArguments(t *testing.T) {
	for _, tc := range []struct{ meta, want string }{
		{"count = 2", ""},
		{"count = 0", ""},
		{"count = -1", "TFCK_COUNT"},
		{"count = 1.5", "TFCK_COUNT"},
		{"count = null", "TFCK_COUNT"},
		{"count = \"a\"", "TFCK_COUNT"},
		{"count = []", "TFCK_COUNT"},
		{"count = 1000000", "TFCK_LIMIT"},
		{"count = 1\n for_each = {}", "TFCK_META"},
		{"for_each = {}", ""},
		{"for_each = { a = 1 }", ""},
		{"for_each = toset([\"a\"])", ""},
		{"for_each = toset([])", ""},
		{"for_each = [\"a\"]", "TFCK_EACH"},
		{"for_each = \"a\"", "TFCK_EACH"},
		{"for_each = null", "TFCK_EACH"},
		{"for_each = toset([1])", "TFCK_EACH"},
		{"for_each = sensitive(toset([\"a\"]))", "TFCK_KEY"},
		{"for_each = sensitive({ a = 1 })", "TFCK_KEY"},
		{"for_each = { a = sensitive(1) }", ""},
	} {
		got := map[string]bool{}
		for _, d := range check(t, snapshot(t, "resource \"terraform_data\" \"a\" {\n "+tc.meta+"\n}")).Diagnostics {
			if d.Severity == "error" || d.Code == "TFCK_LIMIT" {
				got[d.Code] = true
			}
		}
		if len(got) > 1 || tc.want != "" && !got[tc.want] || tc.want == "" && len(got) != 0 {
			t.Errorf("%s: got %v, want %q", tc.meta, got, tc.want)
		}
	}
}

// Each instance records what count.index and each were, numbered in order.
func TestTracedInstanceBindings(t *testing.T) {
	opt := snapshot(t, "resource \"terraform_data\" \"a\" {\n count = 2\n}\nresource \"terraform_data\" \"b\" {\n for_each = { x = 1 }\n}\nresource \"terraform_data\" \"c\" {}")
	var got []string
	for _, n := range check(t, opt).Nodes {
		if n.Kind == "binding" {
			got = append(got, fmt.Sprintf("%s %d %t", n.Address, n.Instance, n.Virtual))
		}
	}
	slices.Sort(got)
	want := []string{
		"terraform_data.a.count.index 1 false", "terraform_data.a.count.index 2 false",
		"terraform_data.b.each.key 1 false", "terraform_data.b.each.value 1 false",
	}
	if !slices.Equal(got, want) {
		t.Fatal(strings.Join(got, "\n"))
	}
	opt.Trace = false
	if r := check(t, opt); len(r.Nodes) != 0 {
		t.Fatal(r.Nodes)
	}
}
