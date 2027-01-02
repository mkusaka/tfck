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

// The kind of ID can be an argument of a function that makes the whole schema.
func TestHelpersWithArguments(t *testing.T) {
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
		"go.mod":     "module example.com/provider\n",
		"ids/ids.go": "package ids\nimport \"" + idPackage + "\"\ntype ThingId struct{}\nfunc (id ThingId) Segments() []resourceids.Segment { return []resourceids.Segment{resourceids.StaticSegment(\"a\", \"things\", \"a\"), resourceids.UserSpecifiedSegment(\"b\", \"b\")} }\n",
		"common/common.go": `package common
import ("sync"; "` + idPackage + `"; "` + validationPackage + `")
func Reference(id resourceids.ResourceId, text string) *schema.Schema { return &schema.Schema{Type: schema.TypeString, Required: true, ValidateFunc: check(id)} }
func check(id resourceids.ResourceId) schema.SchemaValidateFunc {
	return func(input any, key string) (ws []string, errors []error) {
		v, ok := input.(string)
		if !ok { errors = append(errors, fmt.Errorf("no")); return }
		if err := try(v, id); err != nil { errors = append(errors, err) }
		return
	}
}
func try(value string, kind resourceids.ResourceId) error {
	parser := resourceids.NewParserFromResourceIdType(kind)
	if _, err := parser.Parse(value, false); err != nil { return err }
	return nil
}
func Short(longest int) *schema.Schema { return &schema.Schema{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringLenBetween(1, longest)} }
var Document = sync.OnceValue(document(nil))
func document(f func()) func() *schema.Schema { return func() *schema.Schema { return &schema.Schema{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringIsJSON} } }
`,
		"s/thing.go": "package s\nimport (\"example.com/provider/common\"; \"example.com/provider/ids\")\nvar _ = \"x_thing\"\nvar _ = map[string]*schema.Schema{\"thing_id\": common.Reference(&ids.ThingId{}, \"Thing\"), \"short\": common.Short(9), \"long\": common.Short(99), \"policy\": common.Document()}\n",
	}), map[string][]string{"x_thing": {"thing_id", "short", "long", "policy"}}, nil)
	want := map[string][]Limit{"thing_id": {{Kind: "regex", Pattern: "^/?things/[^/]+/?$"}}, "short": {{Kind: "length_range", Min: 1, Max: 9}}, "long": {{Kind: "length_range", Min: 1, Max: 99}}, "policy": {{Kind: "format", Pattern: "JSON"}}}
	if err != nil || !reflect.DeepEqual(got["x_thing"].Limits, want) {
		t.Errorf("%+v %v", got["x_thing"].Limits, err)
	}
}

// A validator of the framework is a type with a method.
func TestValidatorOfFramework(t *testing.T) {
	method := func(body string) string {
		return "func Name() validator.String { return name{} }\ntype name struct{}\nfunc (v name) ValidateString(ctx context.Context, request validator.StringRequest, response *validator.StringResponse) {\n\tif request.ConfigValue.IsNull() || request.ConfigValue.IsUnknown() { return }\n" + body + "\n}\n"
	}
	for name, test := range map[string]struct {
		body string
		want []Limit
	}{
		"match":   {`if !regexp.MustCompile("^a$").MatchString(request.ConfigValue.ValueString()) { response.Diagnostics.Append(validatordiag.InvalidAttributeValueDiagnostic(request.Path, "", "")); return }`, []Limit{{Kind: "regex", Pattern: "^a$"}}},
		"local":   {`value := request.ConfigValue.ValueString(); if _, _, err := net.ParseCIDR(value); err != nil { response.Diagnostics.AddAttributeError(request.Path, "", "") }`, []Limit{{Kind: "format", Pattern: "CIDR block"}}},
		"warning": {`if !regexp.MustCompile("^a$").MatchString(request.ConfigValue.ValueString()) { response.Diagnostics.Append(diag.NewWarningDiagnostic("", "")) }`, nil},
		"earlier": {`if other(request) { return }; if !regexp.MustCompile("^a$").MatchString(request.ConfigValue.ValueString()) { response.Diagnostics.AddError("", "") }`, nil},
	} {
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
			"go.mod":                   "module example.com/provider\n",
			"v/v.go":                   "package v\nimport (\"net\"; \"regexp\"; \"github.com/hashicorp/terraform-plugin-framework/diag\"; \"github.com/hashicorp/terraform-plugin-framework-validators/helpers/validatordiag\")\n" + method(test.body),
			"s/s.go":                   "package s\nimport \"example.com/provider/v\"\nvar _ = \"x_thing\"\nvar prefix = \"^a\" + \"b\"\nvar _ = map[string]schema.Attribute{\"a\": schema.StringAttribute{Optional: true, Validators: []validator.String{v.Name()}}, \"b\": schema.StringAttribute{Optional: true}}\n",
			"s/data_source_x_thing.go": "package s\nvar _ = \"x_thing\"\nfunc adjust(m map[string]*schema.Schema, n string) { m[n].ExactlyOneOf = nil }\n",
		}), map[string][]string{"x_thing": {"a", "b"}}, nil)
		if err != nil || !reflect.DeepEqual(got["x_thing"].Limits["a"], test.want) {
			t.Errorf("%s: %+v %v", name, got["x_thing"].Limits, err)
		}
	}
}

func TestIDOfResource(t *testing.T) {
	ids := "package ids\nimport \"" + idPackage + "\"\n"
	for _, name := range []string{"Queue", "Topic"} {
		ids += "type " + name + "Id struct{}\nfunc Parse" + name + "ID(text string) (*" + name + "Id, error) { return resourceids.NewParserFromResourceIdType(&" + name + "Id{}).Parse(text, false) }\nfunc (id " + name + "Id) Segments() []resourceids.Segment { return []resourceids.Segment{resourceids.StaticSegment(\"a\", \"" + name + "\", \"a\"), resourceids.UserSpecifiedSegment(\"b\", \"b\")} }\n"
	}
	const head = "package s\nimport \"example.com/provider/ids\"\nvar _ = \"x_queue\"\nvar _ = map[string]*schema.Schema{\"name\": {Type: schema.TypeString, Optional: true}}\n"
	const pattern = "^/?Queue/[^/]+/?$"
	for _, tc := range []struct{ name, dir, body, data, want string }{
		{"function", "s/queue", "func read(d *D) { id, err := ids.ParseQueueID(d.Id()) }", "", pattern},
		{"method", "s/queue", "func (r Resource) Read() { id, err := ids.ParseQueueID(meta.Data.Id()) }", "", pattern},
		{"two kinds", "s/queue", "func read(d *D) { ids.ParseQueueID(d.Id()); ids.ParseTopicID(d.Id()) }", "", ""},
		{"another parser", "s/queue", "func read(d *D) { ids.ParseQueueID(d.Id()); parseOther(d.Id()) }", "", ""},
		{"data source", "s/queue", "func read(d *D) { ids.ParseQueueID(d.Id()) }", "func look(d *D) { ids.ParseTopicID(d.Id()) }", pattern},
		{"shared directory", "s/all", "func read(d *D) { ids.ParseQueueID(d.Id()) }", "", ""},
		{"another value", "s/queue", "func read(d *D) { ids.ParseQueueID(d.Name()) }", "", ""},
	} {
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
			"go.mod":                   "module example.com/provider\n",
			"ids/ids.go":               ids,
			tc.dir + "/resource.go":    head + tc.body + "\n",
			tc.dir + "/data_source.go": "package s\nimport \"example.com/provider/ids\"\n" + tc.data + "\n",
		}), map[string][]string{"x_queue": {"name"}}, nil)
		if err != nil || got["x_queue"].ID != tc.want {
			t.Errorf("%s: %q, want %q (%v)", tc.name, got["x_queue"].ID, tc.want, err)
		}
	}
}

func replace(text, old, value string) string { return strings.ReplaceAll(text, old, value) }
