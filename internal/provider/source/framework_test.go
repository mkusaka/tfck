package source

import (
	"context"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/module"

	"github.com/mkusaka/tfck/internal/testutil"
)

func TestFrameworkValidators(t *testing.T) {
	const str, num = "schema.StringAttribute", "schema.Int64Attribute"
	const contains = `slices.Contains(v.ValueEnum().Values(), v.ValueEnum())`
	const reject = `resp.Diagnostics.AddAttributeError(req.Path, "Invalid value", "")`
	const loop = `vs := v.ValueString()
		validValues := tfslices.AppendUnique(v.ValueEnum().Values(), "")
		for _, enumVal := range validValues {
			if vs == string(enumVal) { return }
		}
		` + reject
	enum := func(values ...string) []Limit { return []Limit{{Kind: "enum", Values: values}} }
	ranged := func(kind string, lower, upper int64) []Limit { return []Limit{{Kind: kind, Min: lower, Max: upper}} }
	cases := []struct {
		typ, rest string
		want      []Limit
	}{
		{str, "Validators: []validator.String{stringvalidator.LengthBetween(1, 5)}", ranged("length_range", 1, 5)},
		{str, "Validators: []validator.String{stringvalidator.LengthAtMost(5)}", ranged("length_range", 0, 5)},
		{str, "Validators: []validator.String{stringvalidator.LengthAtLeast(2)}", ranged("length_range", 2, math.MaxInt64)},
		{str, "Validators: []validator.String{stringvalidator.UTF8LengthAtLeast(2)}", nil}, // Characters, not bytes.
		{str, `Validators: []validator.String{stringvalidator.OneOf("a", word)}`, enum("a", "w")},
		{str, `Validators: []validator.String{stringvalidator.OneOf(list...)}`, enum("x", "y")},
		{str, `Validators: []validator.String{stringvalidator.OneOf(missing...)}`, nil},
		{str, `Validators: []validator.String{stringvalidator.OneOf()}`, nil},
		{str, `Validators: []validator.String{stringvalidator.NoneOf("a")}`, nil},
		{str, `Validators: []validator.String{stringvalidator.OneOfCaseInsensitive("a")}`, []Limit{{Kind: "enum", Values: []string{"a"}, IgnoreCase: true}}},
		{str, `Validators: []validator.String{enum.Check[awstypes.Mode]()}`, enum("ON", "OFF")},
		{str, `Validators: []validator.String{enum.CheckFold[awstypes.Mode]()}`, []Limit{{Kind: "enum", Values: []string{"ON", "OFF"}, IgnoreCase: true}}},
		{str, `Validators: []validator.String{stringvalidator.RegexMatches(regexp.MustCompile("^a"), "")}`, []Limit{{Kind: "regex", Pattern: "^a"}}},
		{str, `Validators: []validator.String{lazy.RegexMatches("^b", "")}`, []Limit{{Kind: "regex", Pattern: "^b"}}},
		{str, `Validators: []validator.String{lazy.RegexMatches("(", "")}`, nil},
		{str, `Validators: []validator.String{lazy.StringMatch(1, "")}`, nil},
		// Any one is enough, so none of them is a limit.
		{str, `Validators: []validator.String{stringvalidator.Any(stringvalidator.LengthAtMost(1), stringvalidator.LengthAtLeast(4))}`, nil},
		{str, `Validators: []validator.String{stringvalidator.All(stringvalidator.LengthAtMost(1))}`, ranged("length_range", 0, 1)},
		{str, `Validators: []validator.String{other.LengthAtMost(1)}`, nil},
		{str, `Validators: checks()`, nil},
		{num, "Validators: []validator.Int64{int64validator.Between(1, 5)}", ranged("integer_range", 1, 5)},
		{"schema.Int32Attribute", "Validators: []validator.Int32{int32validator.AtMost(5)}", ranged("integer_range", math.MinInt64, 5)},
		{"schema.Float64Attribute", "Validators: []validator.Float64{float64validator.Between(0, 1.0)}", ranged("number_range", 0, 1)},
		{"schema.Float64Attribute", "Validators: []validator.Float64{float64validator.Between(0, 59.999)}", nil},
		{"schema.ListAttribute", "ElementType: types.StringType, Validators: []validator.List{listvalidator.ValueStringsAre(stringvalidator.LengthAtMost(1))}", []Limit{{Kind: "length_range", Max: 1, Each: true}}},
		{str, "CustomType: fwtypes.EnumType[awstypes.Mode]()", enum("ON", "OFF", "")},
		{str, "CustomType: fwtypes.StrictType[awstypes.Mode]()", enum("ON", "OFF")},
		{str, "CustomType: fwtypes.PositiveType[awstypes.Mode]()", enum("ON", "OFF", "auto")},
		{str, "CustomType: fwtypes.OpenType[awstypes.Mode]()", nil},
		{str, "CustomType: fwtypes.IgnoredType[awstypes.Mode]()", nil},
		{str, "CustomType: fwtypes.WarningType[awstypes.Mode]()", nil},
		{str, "CustomType: fwtypes.AppendWarningType[awstypes.Mode]()", nil},
		{str, "CustomType: fwtypes.BackwardsType[awstypes.Mode]()", nil},
		{str, "CustomType: fwtypes.FallsThroughType[awstypes.Mode]()", nil},
		{str, "CustomType: fwtypes.WrongValueType[awstypes.Mode]()", nil},
		{str, "CustomType: fwtypes.WrongListType[awstypes.Mode]()", nil},
		{str, "CustomType: fwtypes.ConditionalType[awstypes.Mode]()", nil},
		{str, "CustomType: fwtypes.EnumType[awstypes.Unlisted]()", nil},
		{str, "CustomType: fwtypes.ARNType, Validators: []validator.String{stringvalidator.LengthAtMost(1)}", nil},
		{str, "CustomType: fwtypes.StrictType[awstypes.Mode](), Validators: []validator.String{stringvalidator.LengthAtMost(1)}", append(enum("ON", "OFF"), ranged("length_range", 0, 1)...)},
	}
	var body strings.Builder
	var names []string
	for i, tc := range cases {
		name := "f" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		names = append(names, name)
		body.WriteString("\"" + name + "\": " + tc.typ + "{Optional: true, " + tc.rest + "},\n")
	}
	typ := func(name, validate string) string {
		return strings.NewReplacer("xType", strings.ToLower(name)+"Type", "X", name).Replace(`
type xType[T any] struct{}
func XType[T any]() xType[T] { return xType[T]{} }
func (xType[T]) ValueType(ctx context.Context) attr.Value { return X[T]{} }
type X[T any] struct{}
func (v X[T]) ValidateAttribute(ctx context.Context, req xattr.ValidateAttributeRequest, resp *xattr.ValidateAttributeResponse) {
	if v.IsNull() || v.IsUnknown() { return }
	` + validate + "\n}\n")
	}
	files := map[string]string{
		"go.mod": "module example.com/provider\nrequire example.com/sdk v1.0.0\n",
		"fwtypes/types.go": "package fwtypes\n" +
			typ("Enum", loop) +
			typ("Strict", `if !`+contains+` { `+reject+` }`) +
			typ("Positive", `values := v.ValueEnum().Values(); if slices.Contains(append(values, "auto"), v.ValueEnum()) { return }
				resp.Diagnostics.Append(diag.NewAttributeErrorDiagnostic(req.Path, "Invalid value", ""))`) +
			typ("Open", `_ = v.ValueEnum().Values()`) +
			typ("Ignored", `_ = `+contains+`; `+reject) +
			typ("Warning", strings.Replace(loop, "AddAttributeError", "AddAttributeWarning", 1)) +
			typ("AppendWarning", `if !`+contains+` { resp.Diagnostics.Append(diag.NewAttributeWarningDiagnostic(req.Path, "Invalid value", "")) }`) +
			typ("Backwards", `if `+contains+` { `+reject+` }`) +
			typ("FallsThrough", strings.Replace(loop, "{ return }", "{ break }", 1)) +
			typ("WrongValue", strings.Replace(loop, "v.ValueString()", `"ON"`, 1)) +
			typ("WrongList", `_ = v.ValueEnum().Values(); if !slices.Contains([]string{"yes", "no"}, v.ValueString()) { `+reject+` }`) +
			typ("Conditional", `if v.ValueString() == "other" { return }; `+loop),
		"enum/enum.go": "package enum\nimport \"" + frameworkHelpers + "stringvalidator\"\n" + `
func Values[T any]() []string { return nil }
func Check[T any]() validator.String { return stringvalidator.OneOf(Values[T]()...) }
func CheckFold[T any]() validator.String { return stringvalidator.OneOfCaseInsensitive(Values[T]()...) }
`,
		"lazy/lazy.go": "package lazy\n" + `
func RegexMatches(pattern, message string) validator.String { return check{pattern, message} }
func StringMatch(pattern, message string) validator.String { return check{pattern, message} }
`,
		"service/thing.go": "package service\nimport (\"example.com/provider/enum\"; \"example.com/provider/lazy\"; \"example.com/provider/fwtypes\"; awstypes \"example.com/sdk/types\"; \"regexp\"; \"" +
			frameworkHelpers + "stringvalidator\"; \"" + frameworkHelpers + "int64validator\"; \"" + frameworkHelpers + "int32validator\"; \"" + frameworkHelpers + "float64validator\"; \"" + frameworkHelpers + "listvalidator\")\n" +
			"var _ = \"x_thing\"\nconst word = \"w\"\nvar list = []string{\"x\", \"y\"}\nvar _ = map[string]schema.Attribute{\n" + body.String() + "}\n",
	}
	var fetched []string
	fetch := func(_ context.Context, m module.Version, dir string) (map[string][]byte, error) {
		fetched = append(fetched, m.Path+" "+dir)
		return map[string][]byte{"enums.go": []byte("package types\ntype Mode string\nfunc (Mode) Values() []Mode { return []Mode{\"ON\", \"OFF\"} }\ntype Unlisted string\n")}, nil
	}
	got, partial, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"x_thing": names}, fetch)
	if err != nil || partial {
		t.Fatal(partial, err)
	}
	for i, tc := range cases {
		if limits := got["x_thing"].Limits[names[i]]; !reflect.DeepEqual(limits, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.rest, limits, tc.want)
		}
	}
	if len(fetched) != 1 || fetched[0] != "example.com/sdk types" {
		t.Errorf("fetched %v, want only the list of values", fetched)
	}
}

func TestFrameworkBlocks(t *testing.T) {
	const imports = "import (\"" + frameworkHelpers + "listvalidator\"; \"" + frameworkHelpers + "setvalidator\")\n"
	block := func(kind, rest string) string {
		return "schema." + kind + "NestedBlock{NestedObject: schema.NestedBlockObject{}, " + rest + "}"
	}
	blocks := []struct {
		text     string
		min, max int64
		optional bool
	}{
		{block("List", "Validators: []validator.List{listvalidator.IsRequired(), listvalidator.SizeAtMost(1)}"), 1, 1, false},
		{block("List", "Validators: []validator.List{listvalidator.SizeAtMost(3), listvalidator.SizeAtMost(2)}"), 0, 2, false},
		{block("List", "Validators: []validator.List{listvalidator.SizeBetween(2, 4)}"), 2, 4, true},
		{block("List", "Validators: []validator.List{listvalidator.SizeBetween(2, 4), listvalidator.IsRequired()}"), 2, 4, false},
		{block("List", "Validators: []validator.List{listvalidator.SizeAtLeast(2)}"), 2, 0, true},
		{block("Set", "Validators: []validator.Set{setvalidator.IsRequired(), setvalidator.SizeAtLeast(3)}"), 3, 0, false},
		{block("List", "Validators: []validator.List{listvalidator.SizeAtLeast(1)}"), 0, 0, false},
		{block("List", "Validators: []validator.List{listvalidator.SizeAtMost(unknown)}"), 0, 0, false},
		{block("List", "Validators: []validator.List{listvalidator.IsRequired(), listvalidator.SizeAtLeast(3), listvalidator.SizeAtMost(2)}"), 0, 0, false},
		{block("List", "Validators: []validator.List{listvalidator.UniqueValues()}"), 0, 0, false},
		{block("Single", "Validators: []validator.List{listvalidator.IsRequired()}"), 0, 0, false},
		{"schema.StringAttribute{Optional: true, Validators: []validator.List{listvalidator.SizeAtMost(1)}}", 0, 0, false},
	}
	// The attributes alone are less than half of the names.
	body := "func now() { _ = schema.Schema{Attributes: map[string]schema.Attribute{\"name\": schema.StringAttribute{Required: true}}, Blocks: map[string]schema.Block{\n"
	names := []string{"name"}
	for i, b := range blocks {
		name := "b" + string(rune('a'+i))
		names = append(names, name)
		body += "\"" + name + "\": " + b.text + ",\n"
	}
	body += "}} }\n"
	// Old states have schemas of their own, without validators.
	old := strings.NewReplacer("func now() { _ =", "func before() schema.Schema { return", "}} }", "}} }").Replace(body)
	old = regexp.MustCompile(`Validators: [^\n]*\}\},`).ReplaceAllString(old, "},")
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
		"go.mod":     "module example.com/provider\n",
		"s/thing.go": "package s\n" + imports + "var _ = \"x_thing\"\n" + body + old + "func move() { v := before(); _ = resource.StateUpgrader{PriorSchema: &v} }\n",
	}), map[string][]string{"x_thing": names}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, b := range blocks {
		var want []Limit
		if b.min != 0 || b.max != 0 {
			want = []Limit{{Kind: "block_count", Min: b.min, Max: b.max, Optional: b.optional}}
		}
		if limits := got["x_thing"].Limits[names[i+1]]; !reflect.DeepEqual(limits, want) {
			t.Errorf("%s: got %+v, want %+v", b.text, limits, want)
		}
	}
}

func TestFrameworkGroups(t *testing.T) {
	const imports = "import (\"" + frameworkPackages + "/path\"; \"" + frameworkPackages + "/resource\"; \"" + frameworkPackages + "/datasource\"; \"" + frameworkHelpers + "stringvalidator\"; \"" + frameworkHelpers + "resourcevalidator\")\n"
	group := func(kind string, fields ...string) Limit { return Limit{Kind: kind, Fields: fields} }
	for _, tc := range []struct {
		name, validators, method string
		want                     map[string][]Limit
	}{
		{"conflict", `stringvalidator.ConflictsWith(path.MatchRoot("b"))`, "", map[string][]Limit{"a": {group("conflicts_with", "b")}}},
		{"sibling", `stringvalidator.ConflictsWith(path.MatchRelative().AtParent().AtName("b"))`, "", map[string][]Limit{"a": {group("conflicts_with", "b")}}},
		{"one of three", `stringvalidator.ExactlyOneOf(path.MatchRoot("c"), path.MatchRoot("b"))`, "", map[string][]Limit{"a": {group("exactly_one_of", "b", "c")}}},
		{"needs another", `stringvalidator.AlsoRequires(path.MatchRoot("b"))`, "", map[string][]Limit{"b": {group("required_with", "a")}}},
		{"inside a list", `stringvalidator.ConflictsWith(path.MatchRoot("b").AtListIndex(0))`, "", nil},
		{"below itself", `stringvalidator.ConflictsWith(path.MatchRelative().AtName("b"))`, "", nil},
		{"one path unclear", `stringvalidator.ExactlyOneOf(path.MatchRoot("b"), other)`, "", nil},
		{"whole resource", "", `(context.Context) []resource.ConfigValidator { return []resource.ConfigValidator{resourcevalidator.ExactlyOneOf(path.MatchRoot("a"), path.MatchRoot("b"))} }`, map[string][]Limit{"a": {group("exactly_one_of", "b")}}},
		{"at most one", "", `(context.Context) []resource.ConfigValidator { return []resource.ConfigValidator{resourcevalidator.Conflicting(path.MatchRoot("a"), path.MatchRoot("b"), path.MatchRoot("c"))} }`, map[string][]Limit{"a": {group("conflicts_with", "b", "c")}, "b": {group("conflicts_with", "c")}}},
		{"another type", "", `(context.Context) []resource.ConfigValidator { return []resource.ConfigValidator{resourcevalidator.ExactlyOneOf(path.MatchRoot("a"), path.MatchRoot("z"))} }`, nil},
		// The framework never calls this, as in aws_batch_job_definition.
		{"wrong kind", "", `(context.Context) []datasource.ConfigValidator { return []datasource.ConfigValidator{resourcevalidator.ExactlyOneOf(path.MatchRoot("a"), path.MatchRoot("b"))} }`, nil},
		{"built in steps", "", `(context.Context) []resource.ConfigValidator { v := x(); return v }`, nil},
	} {
		method := ""
		if tc.method != "" {
			method = "func (thing) ConfigValidators" + tc.method + "\n"
		}
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
			"go.mod": "module example.com/provider\n",
			"s/thing.go": "package s\n" + imports + "var _ = \"x_thing\"\n" + method + `func now() { _ = schema.Schema{Attributes: map[string]schema.Attribute{
"a": schema.StringAttribute{Optional: true, Validators: []validator.String{` + tc.validators + `}},
"b": schema.StringAttribute{Optional: true}, "c": schema.StringAttribute{Optional: true}}} }`,
		}), map[string][]string{"x_thing": {"a", "b", "c"}}, nil)
		if err != nil || !reflect.DeepEqual(got["x_thing"].Limits, tc.want) {
			t.Errorf("%s: got %+v, want %+v (%v)", tc.name, got["x_thing"].Limits, tc.want, err)
		}
	}
}

func TestNestedFrameworkGroups(t *testing.T) {
	const imports = "import (\"" + frameworkPackages + "/path\"; \"" + frameworkHelpers + "stringvalidator\"; \"" + frameworkHelpers + "objectvalidator\"; \"" + frameworkHelpers + "listvalidator\")\n"
	const sibling = `path.MatchRelative().AtParent().AtName("b")`
	const child = `path.MatchRelative().AtName("b")`
	for _, tc := range []struct {
		name, validators, objectValidators string
		want                               map[string][]Limit
	}{
		{"siblings", `stringvalidator.ExactlyOneOf(` + sibling + `)`, "", map[string][]Limit{"rule.a": {{Kind: "exactly_one_of", Fields: []string{"b"}}}}},
		{"independent calls", `stringvalidator.ExactlyOneOf(` + sibling + `), stringvalidator.ExactlyOneOf(path.MatchRelative().AtParent().AtName("part"))`, "", map[string][]Limit{
			"rule.a": {{Kind: "exactly_one_of", Fields: []string{"b"}}, {Kind: "exactly_one_of", Fields: []string{"part"}}},
		}},
		{"sibling and root", `stringvalidator.ConflictsWith(` + sibling + `, path.MatchRoot("other"))`, "", nil},
		{"sibling and missing", `stringvalidator.AtLeastOneOf(` + sibling + `, path.MatchRelative().AtParent().AtName("other"))`, "", nil},
		{"outside the immediate object", `stringvalidator.ConflictsWith(path.MatchRelative().AtParent().AtParent().AtName("other"))`, "", nil},
		{"child of the argument", `stringvalidator.ConflictsWith(` + child + `)`, "", nil},
		{"child of the object", "", `objectvalidator.ExactlyOneOf(` + child + `), objectvalidator.AtLeastOneOf(` + child + `), objectvalidator.ConflictsWith(` + child + `), objectvalidator.AlsoRequires(` + child + `)`, map[string][]Limit{
			"rule": {{Kind: "exactly_one_of", Fields: []string{"b"}, Object: true}, {Kind: "at_least_one_of", Fields: []string{"b"}, Object: true}, {Kind: "conflicts_with", Fields: []string{"b"}, Object: true}, {Kind: "required_with", Fields: []string{"b"}, Object: true}},
		}},
		{"object child and missing", "", `objectvalidator.AlsoRequires(` + child + `, path.MatchRelative().AtName("other"))`, nil},
		{"object sibling", "", `objectvalidator.ConflictsWith(` + sibling + `)`, nil},
	} {
		for _, kind := range []string{"Block", "Attribute", "Custom set"} {
			t.Run(tc.name+" "+kind, func(t *testing.T) {
				body := `func now() { _ = schema.Schema{Attributes: map[string]schema.Attribute{"other": schema.StringAttribute{Optional: true}}, Blocks: map[string]schema.Block{
"rule": schema.ListNestedBlock{NestedObject: schema.NestedBlockObject{Attributes: map[string]schema.Attribute{
"a": schema.StringAttribute{Optional: true, Validators: []validator.String{` + tc.validators + `}},
"b": schema.StringAttribute{Optional: true}, "part": schema.ListAttribute{Optional: true, ElementType: types.StringType}},
Validators: []validator.Object{` + tc.objectValidators + `}}}}} }`
				want := tc.want
				switch kind {
				case "Attribute":
					body = strings.NewReplacer(`}}, Blocks: map[string]schema.Block{`, `},`, "ListNestedBlock{", "ListNestedAttribute{Optional: true, ", "NestedBlockObject", "NestedAttributeObject").Replace(body)
				case "Custom set":
					body = strings.Replace(body, "ListNestedBlock{", "SetNestedBlock{CustomType: custom, ", 1)
					want = nil
				}
				got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
					"go.mod": "module example.com/provider\n", "s/thing.go": "package s\n" + imports + "var _ = \"x_thing\"\n" + body,
				}), map[string][]string{"x_thing": {"other", "rule"}}, nil)
				if err != nil || !reflect.DeepEqual(got["x_thing"].Limits, want) {
					t.Errorf("got %+v, want %+v (%v)", got["x_thing"].Limits, want, err)
				}
			})
		}
	}
}

func TestNestedSDKGroups(t *testing.T) {
	for _, tc := range []struct {
		name, typ, max, peers string
		want                  []Limit
	}{
		{"one", "List", "MaxItems: 1,", `"rule.0.b", "rule.0.a"`, []Limit{{Kind: "conflicts_with", Fields: []string{"b"}}}},
		{"no maximum", "List", "", `"rule.0.b"`, nil},
		{"two", "List", "MaxItems: 2,", `"rule.0.b"`, nil},
		{"a set", "Set", "MaxItems: 1,", `"rule.0.b"`, nil},
		{"another index", "List", "MaxItems: 1,", `"rule.0.b", "rule.1.b"`, []Limit{{Kind: "conflicts_with", Fields: []string{"b"}}}},
		{"another object", "List", "MaxItems: 1,", `"rule.0.b", "other.0.b"`, []Limit{{Kind: "conflicts_with", Fields: []string{"b"}}}},
		{"missing peer", "List", "MaxItems: 1,", `"rule.0.b", "rule.0.c"`, []Limit{{Kind: "conflicts_with", Fields: []string{"b"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readFields(t, map[string]string{"rule": `{Type: schema.Type` + tc.typ + `, Optional: true, ` + tc.max + `Elem: &schema.Resource{Schema: map[string]*schema.Schema{
"a": {Type: schema.TypeString, Optional: true, ConflictsWith: []string{` + tc.peers + `}},
"b": {Type: schema.TypeString, Optional: true},
}}}`}).Limits
			if !reflect.DeepEqual(got["rule.a"], tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A package for each resource, whose type is named only at run time.
func TestTypesNamedAtRunTime(t *testing.T) {
	schema := func(kind, limit string) string {
		return "package queue\nimport \"" + frameworkHelpers + "stringvalidator\"\nfunc " + kind + "Schema() schema.Schema { return schema.Schema{Attributes: map[string]schema.Attribute{\n" +
			`"name": schema.StringAttribute{Required: true, Validators: []validator.String{stringvalidator.LengthAtMost(` + limit + `)}},` + "\n" +
			`"size": schema.Int64Attribute{Optional: true}}}` + "}\n"
	}
	named := func(kind, suffix string) string {
		return "package queue\nfunc (r *" + kind + ") Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {\n\tresp.TypeName = req.ProviderTypeName + \"" + suffix + "\"\n}\n"
	}
	files := map[string]string{
		"go.mod":                                "module example.com/provider\n",
		"services/queue/schema.go":              schema("Resource", "1"),
		"services/queue/resource.go":            named("Queue", "_queue"),
		"services/queue/data_source_schema.go":  schema("DataSource", "2"),
		"services/queue/data_source.go":         named("DataSource", "_queue"),
		"services/other/schema.go":              schema("Resource", "3"),
		"services/other/resource.go":            named("Other", "_other"),
		"services/unrelated/data_source_any.go": schema("DataSource", "4"),
	}
	names := []string{"name", "size"}
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"x_queue": names, "data.x_queue": names, "x_other": names, "data.x_other": names, "x_missing": names}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for typ, limit := range map[string]int64{"x_queue": 1, "data.x_queue": 2, "x_other": 3} {
		if !reflect.DeepEqual(got[typ].Limits["name"], []Limit{{Kind: "length_range", Max: limit}}) {
			t.Errorf("%s: %+v, want at most %d", typ, got[typ], limit)
		}
	}
	if len(got["data.x_other"].Limits)+len(got["x_missing"].Limits) != 0 {
		t.Errorf("limits without a schema: %+v", got)
	}
}

// The old code of a resource stays in the source after its replacement.
func TestRegisteredImplementation(t *testing.T) {
	resource := func(name, fields string) string {
		return "func " + name + "() *schema.Resource { return &schema.Resource{SchemaFunc: func() map[string]*schema.Schema { return map[string]*schema.Schema{" + fields + "} }} }\n"
	}
	const old = `"name": {Type: schema.TypeString, Optional: true, ForceNew: true}, "size": {Type: schema.TypeInt, Optional: true, ForceNew: true}`
	const now = `"name": {Type: schema.TypeString, Optional: true, ForceNew: true}, "size": {Type: schema.TypeInt, Optional: true}`
	for _, tc := range []struct {
		name, register string
		want           []string
	}{
		{"the old one only", `"x_queue": resourceQueue()`, []string{"name", "size"}},
		{"the new one", `"x_queue": resourceQueueV2()`, []string{"name"}},
		{"through a helper", `"x_queue": wrapped()`, []string{"name"}},
		{"built without a literal", `"x_queue": generated()`, nil},
		{"as a function value", `"x_queue": resourceQueueV2`, []string{"name"}},
		{"another kind of table", `"x_queue": convert()`, []string{"name"}}, // Where the two agree.
	} {
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
			"go.mod":              "module example.com/provider\n",
			"x/provider.go":       "package x\nvar all = map[string]any{" + tc.register + "}\nfunc wrapped() *schema.Resource { return adjust(resourceQueueV2()) }\nfunc generated() *schema.Resource { return build(specs) }\nfunc convert() Converter { return Converter{} }\n",
			"x/resource_queue.go": "package x\n" + resource("resourceQueue", old) + resource("resourceQueueV2", now),
		}), map[string][]string{"x_queue": {"name", "size"}}, nil)
		if err != nil || !slices.Equal(got["x_queue"].Replace, tc.want) {
			t.Errorf("%s: %v, want %v (%v)", tc.name, got["x_queue"].Replace, tc.want, err)
		}
	}
}

// A variable with a similar schema belongs to another resource.
func TestRegisteredVariables(t *testing.T) {
	variable := func(name, size string) string {
		return "var " + name + " = map[string]*schema.Schema{\"name\": {Type: schema.TypeString, Optional: true}, \"kind\": {Type: schema.TypeString, Optional: true}, \"size\": {Type: schema.TypeInt, Optional: true, ForceNew: " + size + "}}\n"
	}
	for name, want := range map[string][]string{"queue": {"size"}, "wrapped": {"size"}, "merged": nil} {
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
			"go.mod":               "module example.com/provider\n",
			"x/provider.go":        "package x\nvar all = map[string]*schema.Resource{\"x_queue\": resourceQueue()}\n",
			"x/queue_schema.go":    "package x\n" + variable("queue", "true") + "var wrapped = adjust(queue)\nvar merged = merge(common, specific)\n",
			"x/resource_queue.go":  "package x\nfunc resourceQueue() *schema.Resource { return &schema.Resource{Schema: " + name + "} }\n",
			"x/old_queue_thing.go": "package x\n" + variable("other", "false"),
		}), map[string][]string{"x_queue": {"name", "kind", "size"}}, nil)
		if err != nil || !slices.Equal(got["x_queue"].Replace, want) {
			t.Errorf("%s: %v, want %v (%v)", name, got["x_queue"].Replace, want, err)
		}
	}
}

func TestElementLimits(t *testing.T) {
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
		"go.mod": "module example.com/provider\n",
		"s/thing.go": "package s\nimport \"" + validationPackage + "\"\nvar _ = \"x_thing\"\nvar _ = map[string]*schema.Schema{\n" +
			`"list": {Type: schema.TypeList, Optional: true, Elem: &schema.Schema{Type: schema.TypeString, ValidateFunc: validation.StringInSlice([]string{"a", "b"}, false)}},
"set": {Type: schema.TypeSet, Optional: true, Elem: &schema.Schema{Type: schema.TypeInt, ValidateFunc: validation.IntAtMost(3)}},
"map": {Type: schema.TypeMap, Optional: true, Elem: &schema.Schema{Type: schema.TypeString, ValidateFunc: validation.StringLenBetween(1, 2)}},
"block": {Type: schema.TypeList, Optional: true, Elem: &schema.Resource{Schema: map[string]*schema.Schema{"name": {Type: schema.TypeString, Optional: true}}}},
}`,
	}), map[string][]string{"x_thing": {"list", "set", "map", "block"}}, nil)
	want := map[string][]Limit{
		"list": {{Kind: "enum", Values: []string{"a", "b"}, Each: true}},
		"set":  {{Kind: "integer_range", Min: math.MinInt64, Max: 3, Each: true}}, // The SDK does not validate elements of maps.
	}
	if err != nil || !reflect.DeepEqual(got["x_thing"].Limits, want) {
		t.Errorf("got %+v, want %+v (%v)", got["x_thing"].Limits, want, err)
	}
}

func TestFormatTypes(t *testing.T) {
	types := func(name, validate string) string {
		return strings.ReplaceAll("var NameType = nameType{}\ntype nameType struct{}\nfunc (nameType) ValueType(ctx context.Context) attr.Value { return NameValue{} }\ntype NameValue struct{}\n"+
			"func (v NameValue) ValidateAttribute(ctx context.Context, req xattr.ValidateAttributeRequest, resp *xattr.ValidateAttributeResponse) {\n\tif v.IsNull() || v.IsUnknown() { return }\n\t"+validate+"\n}\n", "Name", name)
	}
	var source, fields strings.Builder
	names := []string{}
	cases := []struct{ name, validate, want string }{
		{"Checked", `if !arn.IsARN(v.ValueString()) { resp.Diagnostics.AddAttributeError(req.Path, "no", "") }`, "ARN"},
		{"Warned", `if !arn.IsARN(v.ValueString()) { resp.Diagnostics.AddAttributeWarning(req.Path, "no", "") }`, ""},
		{"Reversed", `if arn.IsARN(v.ValueString()) { resp.Diagnostics.AddAttributeError(req.Path, "no", "") }`, ""},
		{"Other", `if !other.IsARN(v.ValueString()) { resp.Diagnostics.AddAttributeError(req.Path, "no", "") }`, ""},
		{"Exempt", `if v.ValueString() == "x" { return }; if !arn.IsARN(v.ValueString()) { resp.Diagnostics.AddAttributeError(req.Path, "no", "") }`, ""},
	}
	for _, tc := range cases {
		source.WriteString(strings.ReplaceAll(types(tc.name, tc.validate), "nameType", "type"+tc.name))
		names = append(names, strings.ToLower(tc.name))
		fields.WriteString("\"" + strings.ToLower(tc.name) + "\": schema.StringAttribute{Optional: true, CustomType: fwtypes." + tc.name + "Type},\n")
	}
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
		"go.mod":           "module example.com/provider\n",
		"fwtypes/types.go": "package fwtypes\nimport (\"github.com/aws/aws-sdk-go-v2/aws/arn\"; \"example.com/other\")\n" + source.String(),
		"s/thing.go":       "package s\nimport \"example.com/provider/fwtypes\"\nvar _ = \"x_thing\"\nvar _ = map[string]schema.Attribute{\n" + fields.String() + "}\n",
	}), map[string][]string{"x_thing": names}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		var want []Limit
		if tc.want != "" {
			want = []Limit{{Kind: "format", Pattern: tc.want}}
		}
		if limits := got["x_thing"].Limits[strings.ToLower(tc.name)]; !reflect.DeepEqual(limits, want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, limits, want)
		}
	}
}

// A method of another package is no implementation of a registered type.
func TestRegisteredInAnotherPackage(t *testing.T) {
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
		"go.mod":      "module example.com/provider\n",
		"provider.go": "package provider\nimport \"example.com/provider/rule\"\nvar all = map[string]any{\"x_rule\": rule.Resource()}\n",
		"rule/rule.go": "package rule\nvar _ = \"x_rule\"\nfunc Resource() *schema.Resource { return &schema.Resource{Schema: with(map[string]*schema.Schema{\n" +
			`"name": {Type: schema.TypeString, Required: true}, "size": {Type: schema.TypeInt, Optional: true}}` + ")} }\n",
		"space_rule/space_rule.go": "package space_rule\nimport \"" + validationPackage + "\"\nvar _ = \"x_rule\"\nfunc (r Other) Arguments() map[string]*schema.Schema { return map[string]*schema.Schema{\n" +
			`"name": {Type: schema.TypeString, Required: true, ValidateFunc: validation.StringLenBetween(6, 50)}, "size": {Type: schema.TypeInt, Optional: true}, "send": {Type: schema.TypeBool, Optional: true}}` + "}\n",
	}), map[string][]string{"x_rule": {"name", "size", "send"}}, nil)
	if err != nil || len(got["x_rule"].Limits) != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

// A small data source resembles its schema even if the provider adds the same
// arguments to all of its types.
func TestInjectedArguments(t *testing.T) {
	arguments := map[string][]string{"data.x_keys": {"id", "region", "secret"}, "data.x_other": {"id", "region", "plain"}}
	for i := range 30 {
		arguments["x_type"+string(rune('a'+i%26))+string(rune('a'+i/26))] = []string{"id", "region", "name"}
	}
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
		"go.mod":                "module example.com/provider\n",
		"s/keys_data_source.go": "package s\nimport \"" + validationPackage + "\"\nvar _ = \"x_keys\"\nvar _ = map[string]*schema.Schema{\"secret\": {Type: schema.TypeString, Required: true, ValidateFunc: validation.StringLenBetween(1, 2)}}\n",
	}), arguments, nil)
	if err != nil || len(got["data.x_keys"].Limits["secret"]) != 1 || len(got["data.x_other"].Limits) != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

// The schema of these resources exists only after the registration has merged
// what they share with what is their own.
func TestAssembledSchemas(t *testing.T) {
	const shared = `var base = map[string]*schema.Schema{"member": {Type: schema.TypeString, Required: true, ValidateFunc: validation.StringLenBetween(1, 9)}, "role": {Type: schema.TypeString, Required: true}}
func Member(parent map[string]*schema.Schema, options ...func()) *schema.Resource {
	return &schema.Resource{Schema: merge(base, parent)}
}
`
	for _, tc := range []struct {
		name, register string
		names          []string
		want           bool
	}{
		{"complete", `{Name: "x_project_member", Schema: shared.Member(own, option)}`, []string{"id", "member", "project", "role"}, true},
		{"behind a function", `{Name: "x_project_member", Schema: wrapped()}`, []string{"member", "project", "role"}, true},
		{"another argument", `{Name: "x_project_member", Schema: shared.Member(own)}`, []string{"member", "project", "role", "extra"}, false},
		{"one too many", `{Name: "x_project_member", Schema: shared.Member(own)}`, []string{"member", "role"}, false},
		{"a part that is computed", `{Name: "x_project_member", Schema: shared.Member(build())}`, []string{"member", "project", "role"}, false},
		{"another type", `{Name: "x_other", Schema: shared.Member(own)}`, []string{"member", "project", "role"}, false},
	} {
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
			"go.mod":           "module example.com/provider\n",
			"shared/shared.go": "package shared\nimport \"" + validationPackage + "\"\n" + shared,
			"own/own.go":       "package own\nimport \"example.com/provider/shared\"\nvar own = map[string]*schema.Schema{\"project\": {Type: schema.TypeString, Required: true}}\nfunc wrapped() *schema.Resource { return shared.Member(own) }\nvar _ = []registry.Entry{" + tc.register + "}\n",
		}), map[string][]string{"x_project_member": tc.names}, nil)
		if err != nil || (len(got["x_project_member"].Limits["member"]) == 1) != tc.want {
			t.Errorf("%s: %+v %v", tc.name, got, err)
		}
	}
}

// During a transition a provider accepts more than its final schema says.
func TestReplacedArguments(t *testing.T) {
	const limited = `{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice([]string{"a"}, false)}`
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{
		"go.mod": "module example.com/provider\n",
		"s/thing.go": "package s\nimport \"" + validationPackage + "\"\nvar _ = \"x_thing\"\nfunc thing() map[string]*schema.Schema {\n\tout := map[string]*schema.Schema{\"kind\": " + limited + ", \"tier\": " + limited + ", \"mode\": " + limited + "}\n" +
			"\tif !features.Next() {\n\t\tout[\"kind\"] = &schema.Schema{Type: schema.TypeString, Optional: true}\n\t\tout[\"tier\"].ValidateFunc = nil\n\t}\n\tvalues[\"mode\"] = 1\n\treturn out\n}\n",
		// This changes a copy for the data source.
		"s/data_source_thing.go": "package s\nfunc data() { out := thing(); out[\"mode\"].ValidateFunc = nil }\n",
	}), map[string][]string{"x_thing": {"kind", "tier", "mode"}}, nil)
	if err != nil || len(got["x_thing"].Limits) != 1 || len(got["x_thing"].Limits["mode"]) != 1 {
		t.Errorf("%+v %v", got["x_thing"].Limits, err)
	}
}

// A list of plain elements has a length, while the schema knows the number of blocks.
func TestItemCounts(t *testing.T) {
	fields := map[string]struct {
		text     string
		min, max int64
	}{
		"both":    {"{Type: schema.TypeList, Optional: true, MinItems: 1, MaxItems: 2, Elem: &schema.Schema{Type: schema.TypeString}}", 1, 2},
		"least":   {"{Type: schema.TypeSet, Optional: true, MinItems: 1, Elem: &schema.Schema{Type: schema.TypeString}}", 1, math.MaxInt64},
		"blocks":  {"{Type: schema.TypeList, Optional: true, MinItems: 1, Elem: &schema.Resource{Schema: map[string]*schema.Schema{}}}", 0, 0},
		"any":     {"{Type: schema.TypeList, Optional: true, Elem: &schema.Schema{Type: schema.TypeString}}", 0, 0},
		"map":     {"{Type: schema.TypeMap, Optional: true, MinItems: 1, Elem: &schema.Schema{Type: schema.TypeString}}", 0, 0},
		"between": {"schema.SetAttribute{Optional: true, Validators: []validator.Set{setvalidator.SizeBetween(1, 3)}}", 1, 3},
		"most":    {"schema.ListNestedAttribute{Optional: true, Validators: []validator.List{listvalidator.SizeAtMost(4)}}", 0, 4},
	}
	names := slices.Sorted(maps.Keys(fields))
	text := "package s\nimport (\"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator\"; \"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator\")\nvar _ = \"x_thing\"\nvar _ = map[string]*schema.Schema{\n"
	for _, name := range names {
		text += fmt.Sprintf("%q: %s,\n", name, fields[name].text)
	}
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, map[string]string{"go.mod": "module example.com/provider\n", "s/thing.go": text + "}\n"}), map[string][]string{"x_thing": names}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		var want []Limit
		if f := fields[name]; f.max != 0 {
			want = []Limit{{Kind: "item_count", Min: f.min, Max: f.max}}
		}
		if limits := got["x_thing"].Limits[name]; !reflect.DeepEqual(limits, want) {
			t.Errorf("%s: got %+v, want %+v", name, limits, want)
		}
	}
}
