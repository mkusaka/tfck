package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

func TestCatalogRejects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	load := func(text string) (*Registry, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return Load("", path)
	}
	digest := strings.Repeat("a", 64)
	provenance := func(provider, version, sha string) string {
		return fmt.Sprintf(`{"version":1,"provenance":{"x_item":{"provider":%q,"version":%q,"sha256":%q}},"resources":{"x_item":{}}}`, provider, version, sha)
	}
	rule := func(text string) string { return `{"version":1,"resources":{"x_item":{"a":[` + text + `]}}}` }
	for _, text := range []string{
		`{"version":2,"resources":{}}`, `{"version":1}`, `{"version":1,"resources":{},"extra":1}`, `{"version":1,"resources":{}} {}`,
		provenance("bad", "1.0.0", digest), provenance("registry.terraform.io/hashicorp/x", "one", digest), provenance("registry.terraform.io/hashicorp/x", "1.0.0", "short"),
		`{"version":1,"provenance":{},"resources":{"x_item":{}}}`,
		`{"version":1,"resources":{"":{}}}`, `{"version":1,"resources":{"x_item":{"":[]}}}`,
		rule(`{"kind":"other"}`), rule(`{"kind":"integer_range","min":2,"max":1}`), rule(`{"kind":"integer_range","fields":["b"]}`),
		rule(`{"kind":"regex"}`), rule(`{"kind":"regex","pattern":"("}`), rule(`{"kind":"regex","pattern":"a","fields":["b"]}`),
		rule(`{"kind":"enum"}`), rule(`{"kind":"enum","values":["v"],"fields":["b"]}`),
		rule(`{"kind":"conflicts_with"}`), rule(`{"kind":"conflicts_with","fields":["a"]}`), rule(`{"kind":"conflicts_with","fields":[""]}`), rule(`{"kind":"conflicts_with","fields":["b","b"]}`),
	} {
		if _, err := load(text); err != invalidCatalog {
			t.Error(text, err)
		}
	}
	if _, err := load(rule(`{"kind":"integer_range","min":1,"max":1}`)); err != nil {
		t.Fatal(err)
	}
	// A short provider address is completed.
	r, err := load(provenance("registry.terraform.io/hashicorp/x", "1.0.0", digest))
	if err != nil {
		t.Fatal(err)
	}
	if name, version, ok := r.Provenance("x_item"); !ok || name != "registry.terraform.io/hashicorp/x" || version != "1.0.0" || !r.HasVersionedCatalog() {
		t.Fatal(name, version, ok)
	}
}

func TestConstraintChecks(t *testing.T) {
	s := cty.StringVal
	enum := Constraint{Kind: "enum", Values: []string{"Ab"}}
	for _, tc := range []struct {
		c    Constraint
		v    cty.Value
		want string
	}{
		{enum, s("Ab"), ""}, {enum, s("ab"), "error"}, {Constraint{Kind: "enum", Values: []string{"Ab"}, IgnoreCase: true}, s("aB"), ""},
		{Constraint{Kind: "enum", Values: []string{"Ab"}, IgnoreCase: true}, s("b"), "error"},
		{enum, cty.NilVal, ""}, {enum, cty.NullVal(cty.String), ""}, {enum, cty.UnknownVal(cty.String), "deferred"},
		{enum, cty.EmptyObjectVal, "error"},
		{Constraint{Kind: "integer_range", Min: 1, Max: 2}, s("x"), "error"},
		{Constraint{Kind: "integer_range", Min: 1, Max: 2}, s("2"), ""},
		{Constraint{Kind: "length_range", Min: 2, Max: 3}, s("abcd"), "error"},
		{Constraint{Kind: "not_regex", Pattern: "-$", pattern: regexp.MustCompile("-$")}, s("a-"), "error"},
		{Constraint{Kind: "not_regex", Pattern: "-$", pattern: regexp.MustCompile("-$")}, s("a"), ""},
	} {
		var ds diagnostics
		tc.c.check("a", map[string]cty.Value{"a": tc.v}, &ds)
		got := ""
		for _, d := range ds {
			got += d.Severity
		}
		if got != tc.want {
			t.Errorf("%s %#v: %v", tc.c.Kind, tc.v, ds)
		}
	}
	for c, want := range map[*Constraint]string{
		{Kind: "integer_range", Min: 1, Max: 1<<63 - 1}:   "integer of at least 1",
		{Kind: "integer_range", Min: -1 << 63, Max: 2}:    "integer of at most 2",
		{Kind: "length_range", Min: 1, Max: 1<<63 - 1}:    "at least 1 characters",
		{Kind: "length_range", Min: 1, Max: 2}:            "1 to 2 characters",
		{Kind: "conflicts_with", Fields: []string{"b c"}}: "do not set a together with any of <redacted>",
	} {
		if got := c.Expectation("a"); got != want {
			t.Error(got, want)
		}
	}
	for c, want := range map[*Constraint]string{
		{Kind: "integer_range"}: `{"kind":"integer_range","min":0,"max":0}`,
		{Kind: "length_range"}:  `{"kind":"length_range","min":0,"max":0}`,
	} {
		if got, err := c.MarshalJSON(); err != nil || string(got) != want {
			t.Error(string(got), err)
		}
	}
}
