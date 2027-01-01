package source

import (
	"context"
	"math"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/mod/module"

	"github.com/mkusaka/tfck/internal/testutil"
)

func TestFrameworkValidators(t *testing.T) {
	const str, num = "schema.StringAttribute", "schema.Int64Attribute"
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
		{"schema.Float64Attribute", "Validators: []validator.Float64{float64validator.Between(1, 5)}", nil},
		{"schema.ListAttribute", "ElementType: types.StringType, Validators: []validator.List{listvalidator.ValueStringsAre(stringvalidator.LengthAtMost(1))}", nil},
		{str, "CustomType: fwtypes.EnumType[awstypes.Mode]()", enum("ON", "OFF", "")},
		{str, "CustomType: fwtypes.StrictType[awstypes.Mode]()", enum("ON", "OFF")},
		{str, "CustomType: fwtypes.OpenType[awstypes.Mode]()", nil},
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
func (v X[T]) ValidateAttribute(ctx context.Context) { ` + validate + " }\n")
	}
	files := map[string]string{
		"go.mod": "module example.com/provider\nrequire example.com/sdk v1.0.0\n",
		"fwtypes/types.go": "package fwtypes\n" +
			typ("Enum", `valid := append(v.Value().Values(), ""); check(valid)`) + typ("Strict", "check(v.Value().Values())") + typ("Open", "check(v)"),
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
