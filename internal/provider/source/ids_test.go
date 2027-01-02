package source

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/testutil"
)

func TestIDsFromSegments(t *testing.T) {
	const parse = `(text string) (*ThingId, error) {
	parser := resourceids.NewParserFromResourceIdType(&ThingId{})
	parsed, err := parser.Parse(text, FOLD)
	return build(parsed), err
}
`
	ids := "package ids\nimport \"" + idPackage + "\"\ntype ThingId struct{}\nfunc ParseThingID" + replace(parse, "FOLD", "false") + "func ParseThingIDInsensitively" + replace(parse, "FOLD", "true") + `
func ValidateThingID(input interface{}, key string) (warnings []string, errors []error) {
	v, ok := input.(string)
	if !ok {
		errors = append(errors, fmt.Errorf("expected a string"))
		return
	}
	if _, err := ParseThingID(v); err != nil {
		errors = append(errors, err)
	}
	return
}
func (id ThingId) Segments() []resourceids.Segment {
	return []resourceids.Segment{SEGMENTS}
}
`
	const segments = `resourceids.StaticSegment("groups", "groups", "groups"), resourceids.ResourceGroupSegment("group", "g"), resourceids.ResourceProviderSegment("provider", "A.B", "A.B"), resourceids.ConstantSegment("kind", []string{"x"}, "x"), resourceids.UserSpecifiedSegment("name", "n")`
	for _, tc := range []struct{ name, validator, segments, want string }{
		{"validator", "ids.ValidateThingID", segments, `^/?groups/[^/]+/A\.B/[^/]+/[^/]+/?$`},
		{"parser as an argument", "parses(ids.ParseThingIDInsensitively)", segments, `^(?i)/?groups/[^/]+/A\.B/[^/]+/[^/]+/?$`},
		{"scope in front", "ids.ValidateThingID", `resourceids.ScopeSegment("scope", "s"), resourceids.StaticSegment("a", "a", "a")`, `^.+/a/?$`},
		{"only a scope", "ids.ValidateThingID", `resourceids.ScopeSegment("scope", "s")`, ""},
		{"scope in the middle", "ids.ValidateThingID", `resourceids.StaticSegment("a", "a", "a"), resourceids.ScopeSegment("scope", "s"), resourceids.StaticSegment("b", "b", "b")`, ""},
		{"unknown segment", "ids.ValidateThingID", `resourceids.StaticSegment("a", "a", "a"), resourceids.DataPlaneBaseURISegment("u", "u")`, ""},
	} {
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
			"go.mod":     "module example.com/provider\n",
			"ids/ids.go": replace(ids, "SEGMENTS", tc.segments),
			"s/thing.go": "package s\nimport \"example.com/provider/ids\"\nvar _ = \"x_thing\"\nfunc parses[T any](parser func(string) (T, error)) func(any, string) ([]string, []error) {\n\treturn func(i any, k string) ([]string, []error) {\n\t\tv, ok := i.(string)\n\t\tif !ok {\n\t\t\treturn nil, []error{fmt.Errorf(\"no\")}\n\t\t}\n\t\t_, err := parser(v)\n\t\tif err != nil {\n\t\t\treturn nil, []error{err}\n\t\t}\n\t\treturn nil, nil\n\t}\n}\nvar _ = map[string]*schema.Schema{\"id\": {Type: schema.TypeString, Required: true, ValidateFunc: " + tc.validator + "}}\n",
		}), map[string][]string{"x_thing": {"id"}}, nil)
		var want []Limit
		if tc.want != "" {
			want = []Limit{{Kind: "regex", Pattern: tc.want}}
		}
		if limits := got["x_thing"].Limits["id"]; err != nil || !reflect.DeepEqual(limits, want) {
			t.Errorf("%s: %+v %v", tc.name, limits, err)
		}
	}
}

func replace(text, old, value string) string { return strings.ReplaceAll(text, old, value) }
