package source

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/mod/module"

	"github.com/mkusaka/tfck/internal/testutil"
)

const sourceImports = "import (\"example.com/provider/verify\"; \"example.com/provider/names\"; \"" + validationPackage + "\"; \"regexp\")\n"

// readFields reads the arguments of one resource, each written as a schema literal.
func readFields(t *testing.T, fields map[string]string) Facts {
	t.Helper()
	var body, list strings.Builder
	var names []string
	for name, text := range fields {
		names = append(names, name)
		body.WriteString("\"" + name + "\": " + text + ",\n")
	}
	list.WriteString("package service\n" + sourceImports + `
var _ = "x_thing"
const word = "w"
var shared = []string{"a", "b"}
var aliased = shared
var empty = []string{}
func both() []string { return nil }
func thing(parameter []string) {
	local := 1
	twice := func() *schema.Schema { return &schema.Schema{Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringLenBetween(1, 2)} }
	for _, each := range parameter {
		_ = each
	}
	var declared int
	_, _ = local, declared
	_ = map[string]*schema.Schema{
` + body.String() + "}\n}\n")
	files := map[string]string{
		"go.mod":         "module example.com/provider\n",
		"names/names.go": "package names\nconst Word = \"imported\"\nvar List = []string{\"x\"}\nconst Bound = \"^b\"\ntype Mode string\nfunc (Mode) Values() []Mode { return []Mode{\"ON\", \"OFF\"} }\n",
		"verify/verify.go": "package verify\nimport \"" + validationPackage + "\"\n" + `
func Between(low, high int) schema.SchemaValidateFunc { return validation.IntBetween(low, high) }
func Twice(v schema.SchemaValidateFunc) schema.SchemaValidateFunc { return validation.All(v) }
func Wrapped() schema.SchemaValidateFunc { return Twice(validation.IntAtLeast(2)) }
func Many(v ...int) schema.SchemaValidateFunc { return validation.IntAtLeast(1) }
func TwoResults() (int, int) { return 1, 2 }
func Lines() schema.SchemaValidateFunc { x(); return validation.IntAtLeast(1) }
func Outside()
func Loop() schema.SchemaValidateFunc { return Loop() }
func Join(v ...string) []string { return v }
func One(v string) []string { return nil }
func Pair(a string, b ...string) []string { return nil }
func Number() int { return 1 }
type Kind string
const KindX Kind = "x"
func Listed() []string { return []string{string(KindX), "y"} }
func AppendUnique(values []string, more ...string) []string { return nil }
func Without(values []string, more ...string) []string { return nil }
func Slice[T ~string](values ...T) []string { return nil }
func InSlice(values []string, fold bool) schema.SchemaValidateFunc { return validation.StringInSlice(values, fold) }
func Array() [1]string { return [1]string{} }
func Ints(v ...string) []int { return nil }
`,
		"service/thing.go": list.String(),
	}
	got, partial, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"x_thing": names}, nil)
	if err != nil || partial {
		t.Fatal(partial, err)
	}
	return got["x_thing"]
}

func TestSourceValidators(t *testing.T) {
	const str, num, flt = "schema.TypeString", "schema.TypeInt", "schema.TypeFloat"
	enum := func(values ...string) []Limit { return []Limit{{Kind: "enum", Values: values}} }
	between := func(lower, upper int64) []Limit {
		return []Limit{{Kind: "integer_range", Min: lower, Max: upper}}
	}
	length := func(lower, upper int64) []Limit {
		return []Limit{{Kind: "length_range", Min: lower, Max: upper}}
	}
	cases := []struct {
		typ, validator string
		want           []Limit
	}{
		{num, "validation.IntBetween(1, 5)", between(1, 5)},
		{flt, "validation.IntBetween(-5, (5))", between(-5, 5)},
		{num, "validation.IntBetween(5, 5)", between(5, 5)},
		{num, "validation.IntBetween(5, 1)", nil},
		{num, "validation.IntBetween(0x10, 2+3*4)", nil},
		{num, "validation.IntBetween(2*3-1, 2*3+1)", between(5, 7)},
		{num, "validation.IntBetween(0*1, 0+0)", between(0, 0)},
		{num, "validation.IntBetween(2147483647*1, 1*2147483647)", between(math.MaxInt32, math.MaxInt32)},
		{num, "validation.IntAtLeast(2147483648*1)", nil},
		{num, "validation.IntAtLeast(1*2147483648)", nil},
		{num, "validation.IntAtLeast(-1*2)", nil},
		{num, "validation.IntAtLeast(2*-1)", nil},
		{num, "validation.IntAtLeast(1<<4)", nil},
		{num, "validation.IntAtLeast(8/2)", nil},
		{num, "validation.IntAtLeast(unknown+1)", nil},
		{num, "validation.IntAtLeast(1+unknown)", nil},
		{num, "validation.IntAtLeast(unknown)", nil},
		{num, "validation.IntAtLeast(1.5)", nil},
		{num, "validation.IntAtLeast(!1)", nil},
		{num, "validation.IntAtLeast(1, 2)", nil},
		{num, "validation.IntAtMost(9)", between(math.MinInt64, 9)},
		{num, "validation.IntAtMost(9, 1)", nil},
		{num, "validation.IntBetween(1)", nil},
		{num, "validation.IntBetween(unknown, 4)", nil},
		{str, "validation.StringLenBetween(2, 4)", length(2, 4)},
		{str, "validation.StringLenBetween(2)", nil},
		{str, "validation.StringIsNotEmpty", length(1, math.MaxInt64)},
		{num, "validation.IsPortNumber", between(1, 65535)},
		{num, "validation.IntInSlice([]int{3, 4})", enum("3", "4")},
		{num, "validation.IntInSlice([]int{})", nil},
		{num, "validation.IntInSlice([]int{1, unknown})", nil},
		{num, "validation.IntInSlice(values)", nil},
		{num, "validation.IntInSlice([]int{1}, 2)", nil},
		{str, "validation.StringInSlice([]string{\"a\", word, names.Word, string(word)}, false)", enum("a", "w", "imported", "w")},
		{str, "validation.StringInSlice(shared, false)", enum("a", "b")},
		{str, "validation.StringInSlice(aliased, false)", enum("a", "b")},
		{str, "validation.StringInSlice(names.List, false)", enum("x")},
		{str, "validation.StringInSlice(verify.Join(word, \"z\"), false)", enum("w", "z")},
		{str, "validation.StringInSlice(verify.Join(shared...), false)", nil},
		{str, "validation.StringInSlice(verify.Join(), false)", nil},
		{str, "validation.StringInSlice(verify.Join(unknown), false)", nil},
		{str, "validation.StringInSlice(verify.One(word), false)", nil},
		{str, "validation.StringInSlice(verify.Pair(word), false)", nil},
		{str, "validation.StringInSlice(verify.Number(), false)", nil},
		{str, "validation.StringInSlice(verify.Array(), false)", nil},
		{str, "validation.StringInSlice(verify.Ints(word), false)", nil},
		{str, "validation.StringInSlice(verify.Missing(word), false)", nil},
		{str, "validation.StringInSlice(empty, false)", nil},
		{str, "validation.StringInSlice([]string{}, false)", nil},
		{str, "validation.StringInSlice([]string{local}, false)", nil},
		{str, "validation.StringInSlice([]string{each}, false)", nil},
		{str, "validation.StringInSlice([]string{declared}, false)", nil},
		{str, "validation.StringInSlice(parameter, false)", nil},
		{str, "validation.StringInSlice([]string{local.Word}, false)", nil},
		{str, "validation.StringInSlice([]string{'a'}, false)", nil},
		{str, "validation.StringInSlice([]string{1}, false)", nil},
		{str, "validation.StringInSlice([]string{missing}, false)", nil},
		{str, "validation.StringInSlice(map[string]int{\"a\": 1}, false)", nil},
		{str, "validation.StringInSlice(shared, fold)", nil},
		{str, "validation.StringInSlice(shared, isFold())", nil},
		{str, "validation.StringInSlice(shared)", nil},
		{str, "validation.StringMatch(regexp.MustCompile(names.Bound), \"\")", []Limit{{Kind: "regex", Pattern: "^b"}}},
		{str, "validation.StringMatch(regexp.MustCompile(\"\"), \"\")", nil},
		{str, "validation.StringMatch(regexp.MustCompile(\"(\"), \"\")", nil},
		{str, "validation.StringMatch(regexp.MustCompile(unknown), \"\")", nil},
		{str, "validation.StringMatch(regexp.MustCompilePOSIX(\"a\"), \"\")", nil},
		{str, "validation.StringMatch(other(\"a\"), \"\")", nil},
		{str, "validation.StringMatch(regexp.MustCompile(\"a\", \"b\"), \"\")", nil},
		{str, "validation.StringMatch(pattern, \"\")", nil},
		{str, "validation.StringMatch(regexp.MustCompile(\"a\"))", nil},
		{str, "validation.StringDoesNotMatch(regexp.MustCompile(\"a\"), \"\")", []Limit{{Kind: "not_regex", Pattern: "a"}}},
		{num, "validation.ToDiagFunc(validation.IntAtLeast(1))", between(1, math.MaxInt64)},
		{num, "validation.ToDiagFunc()", nil},
		{num, "validation.AllDiag(validation.IntAtLeast(1))", between(1, math.MaxInt64)},
		{num, "validation.All(list...)", nil},
		{num, "verify.Between(3, 4)", between(3, 4)},
		{num, "verify.Between(3)", nil},
		{num, "verify.Between(3, 4, 5)", nil},
		{num, "verify.Wrapped()", between(2, math.MaxInt64)},
		{num, "verify.Many(1)", []Limit{{Kind: "integer_range", Min: 1, Max: math.MaxInt64}}},
		{num, "verify.Lines()", nil},
		{num, "verify.Outside()", nil},
		{num, "verify.Loop()", nil},
		{num, "verify.TwoResults()", nil},
		{num, "verify.Missing()", nil},
		{num, "names.Word", nil},
		// Only a validator of a scalar applies to the argument itself.
		{"schema.TypeList", "validation.IntAtLeast(1)", nil},
	}
	fields, want := map[string]string{}, map[string][]Limit{}
	for i, tc := range cases {
		name := "f" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		fields[name] = "{Type: " + tc.typ + ", Optional: true, ValidateFunc: " + tc.validator + "}"
		if tc.want != nil {
			want[name] = tc.want
		}
	}
	got := readFields(t, fields).Limits
	for i, tc := range cases {
		name := "f" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		if !reflect.DeepEqual(got[name], want[name]) {
			t.Errorf("%s: got %+v, want %+v", tc.validator, got[name], tc.want)
		}
	}
}

func TestSourceGroups(t *testing.T) {
	const s = "{Type: schema.TypeString, Optional: true"
	got := readFields(t, map[string]string{
		// A peer behind a block path leaves the whole group out, unless each pair counts.
		"a": s + ", ConflictsWith: []string{\"b\", \"c.0.d\"}}",
		"p": s + ", ExactlyOneOf: []string{\"b\", \"c.0.d\"}}",
		"b": s + "}",
		"c": s + ", AtLeastOneOf: []string{\"e\", \"c\", \"d\", \"d\"}}",
		"d": s + ", AtLeastOneOf: []string{\"c\", \"d\", \"e\"}}",
		"e": s + ", AtLeastOneOf: []string{\"e\"}}",
		"f": s + ", RequiredWith: []string{\"g\"}}",
		"g": s + ", RequiredWith: []string{\"f\"}}",
		"h": s + ", ConflictsWith: []string{\"i\", \"j\"}}",
		"i": s + ", ConflictsWith: []string{\"h\"}}",
		"j": s + "}",
		"k": s + ", ExactlyOneOf: []string{\"l\", \"m\"}}",
		"l": s + ", ExactlyOneOf: []string{\"k\"}}",
		"m": s + "}",
		"n": s + ", ExactlyOneOf: []string{\"o\"}}",
		"o": s + ", ConflictsWith: []string{\"n\"}}",
	}).Limits
	want := map[string][]Limit{
		"a": {{Kind: "conflicts_with", Fields: []string{"b"}}},
		"c": {{Kind: "at_least_one_of", Fields: []string{"d", "e"}}},
		"g": {{Kind: "required_with", Fields: []string{"f"}}},
		"f": {{Kind: "required_with", Fields: []string{"g"}}},
		"h": {{Kind: "conflicts_with", Fields: []string{"i", "j"}}},
		"k": {{Kind: "exactly_one_of", Fields: []string{"l", "m"}}},
		// A smaller group is a rule of its own.
		"l": {{Kind: "exactly_one_of", Fields: []string{"k"}}},
		"n": {{Kind: "exactly_one_of", Fields: []string{"o"}}},
		"o": {{Kind: "conflicts_with", Fields: []string{"n"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestSourceDefaultsAndReplacement(t *testing.T) {
	const s = "{Type: schema.TypeString, Optional: true, "
	unknown := "?"
	cases := map[string]struct {
		text    string
		value   string // "?" for a computed default, which is not recorded.
		replace bool
	}{
		"quoted":   {s + "Default: \"x\"}", `"x"`, false},
		"int":      {s + "Default: 1_000}", "1000", false},
		"float":    {s + "Default: 1.5}", "1.5", false},
		"octal":    {s + "Default: 0600}", "384", false},
		"hex":      {s + "Default: 0x10}", "16", false},
		"million":  {s + "Default: 1000000}", "1000000", false},
		"negative": {s + "Default: -2}", "-2", false},
		"nottext":  {s + "Default: -\"x\"}", unknown, false},
		"notsign":  {s + "Default: !1}", unknown, false},
		"notknown": {s + "Default: -other}", unknown, false},
		"yes":      {s + "Default: true}", "true", false},
		"no":       {s + "Default: false}", "false", false},
		"nothing":  {s + "Default: nil}", "", false},
		"constant": {s + "Default: word}", `"w"`, false},
		"imported": {s + "Default: names.Word}", `"imported"`, false},
		"nowhere":  {s + "Default: names.Nowhere}", unknown, false},
		"variable": {s + "Default: other}", unknown, false},
		"rune":     {s + "Default: 'x'}", unknown, false},
		"static":   {s + "Default: stringdefault.StaticString(\"y\")}", `"y"`, false},
		"convert":  {s + "Default: string(names.Word)}", `"imported"`, false},
		"call":     {s + "Default: compute(\"y\")}", unknown, false},
		"method":   {s + "Default: pkg.Compute(\"y\")}", unknown, false},
		"twoargs":  {s + "Default: pkg.StaticPair(1, 2)}", unknown, false},
		"convert2": {s + "Default: string(1, 2)}", unknown, false},
		"deffunc":  {s + "DefaultFunc: envDefault}", unknown, false},
		"forced":   {s + "ForceNew: true}", "", true},
		"free":     {s + "ForceNew: false}", "", false},
		"maybe":    {s + "ForceNew: maybe}", "", false},
		"computed": {s + "ForceNew: compute()}", "", false},
		"plan":     {s + "PlanModifiers: []x{m.RequiresReplace()}}", "", true},
		"planif":   {s + "PlanModifiers: []x{m.RequiresReplaceIf(f)}}", "", false},
		"planboth": {s + "PlanModifiers: []x{m.RequiresReplace(), m.RequiresReplaceIfConfigured()}}", "", true},
		"planuse":  {s + "PlanModifiers: []x{m.UseStateForUnknown()}}", "", false},
	}
	fields := map[string]string{}
	for name, tc := range cases {
		fields[name] = tc.text
	}
	got := readFields(t, fields)
	for name, tc := range cases {
		value, known := got.Defaults[name]
		if !known {
			value = unknown
		}
		if value != tc.value || slices.Contains(got.Replace, name) != tc.replace {
			t.Errorf("%s %s: default %q replace %v", name, tc.text, value, slices.Contains(got.Replace, name))
		}
	}
}

// The layout of large providers: generic enum helpers in the provider and the
// enumerations in modules that it requires.
func TestSourceDependencyValues(t *testing.T) {
	const enumImports = "import (\"" + validationPackage + "\")\n"
	files := map[string]string{
		"go.mod": `module example.com/provider
require (
	example.com/sdk v1.0.0
	example.com/sdk/service/x v1.2.0
	example.com/unused v1.0.0
)
`,
		"enum/enum.go": "package enum\n" + enumImports + `
func Values[T valueser[T]]() []string { var t T; return nil }
func Slice[T ~string](l ...T) []string { return nil }
func Validate[T valueser[T]]() schema.SchemaValidateFunc { return validate[T](false) }
func ValidateIgnoreCase[T valueser[T]]() schema.SchemaValidateFunc { return validate[T](true) }
func validate[T valueser[T]](fold bool) schema.SchemaValidateFunc { return validation.StringInSlice(Values[T](), fold) }
func Direct[T valueser[T]]() schema.SchemaValidateFunc { return validation.StringInSlice(Values[T](), true) }
func Nothing[T valueser[T]]() schema.SchemaValidateFunc { return other[T]() }
func Plain[T valueser[T]]() schema.SchemaValidateFunc { return validation.StringInSlice(list(), false) }
func Recursive[T valueser[T]]() schema.SchemaValidateFunc { return Recursive[T]() }
func NotGeneric() schema.SchemaValidateFunc { return validate[types.Mode](false) }
`,
		"service/thing.go": `package service
import ("example.com/provider/enum"; "example.com/sdk/service/x/types"; other "example.com/sdk/other"; "example.com/elsewhere"; "` + validationPackage + `")
var _ = "x_thing"
var _ = map[string]*schema.Schema{
	"exact":     {Type: schema.TypeString, Optional: true, ValidateFunc: enum.Validate[types.Mode]()},
	"fold":      {Type: schema.TypeString, Optional: true, ValidateDiagFunc: enum.ValidateIgnoreCase[types.Mode]()},
	"direct":    {Type: schema.TypeString, Optional: true, ValidateFunc: enum.Direct[types.Mode]()},
	"values":    {Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice(enum.Values[types.Mode](), false)},
	"slice":     {Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice(enum.Slice(types.ModeA, other.Word), false)},
	"nothing":   {Type: schema.TypeString, Optional: true, ValidateFunc: enum.Nothing[types.Mode]()},
	"plain":     {Type: schema.TypeString, Optional: true, ValidateFunc: enum.Plain[types.Mode]()},
	"recursive": {Type: schema.TypeString, Optional: true, ValidateFunc: enum.Recursive[types.Mode]()},
	"generic":   {Type: schema.TypeString, Optional: true, ValidateFunc: enum.NotGeneric[types.Mode]()},
	"unlisted":  {Type: schema.TypeString, Optional: true, ValidateFunc: enum.Validate[types.Unlisted]()},
	"absent":    {Type: schema.TypeString, Optional: true, ValidateFunc: enum.Validate[elsewhere.Mode](), Default: elsewhere.Word},
}
`,
		"vendor/example.com/skipped/x.go": "package x\nvar ForceNew = map[string]*schema.Schema{\"exact\": {Type: schema.TypeString, Optional: true}}\n",
	}
	// Each list below is one that a reader must not accept.
	modeFile := `package types
type Mode string
const ModeA Mode = "a"
func (Mode) Values() []Mode { return []Mode{"a", "b"} }
type Unlisted string
func (u *Unlisted) Values() []Unlisted { return []Unlisted{"a"} }
func (Unlisted) Values(int) []Unlisted { return []Unlisted{"a"} }
func (Unlisted) Other() []Unlisted { return []Unlisted{"a"} }
func (Unlisted) Values() []Unlisted { x(); return []Unlisted{"a"} }
func (Unlisted) Values() []Unlisted { return []Unlisted{ModeA} }
func (Unlisted) Values() []Unlisted { return []Unlisted{1} }
func (Unlisted) Values() []Unlisted { return list }
func (Unlisted) Values() ([]Unlisted, error) { return nil, nil }
func (Unlisted) Values() []Unlisted
func (Unlisted) Values() { panic(1) }
`
	type request struct{ module, version, dir string }
	var mu sync.Mutex
	var asked []request
	fetch := func(fail bool) Fetch {
		return func(_ context.Context, mod module.Version, dir string) (map[string][]byte, error) {
			mu.Lock()
			asked = append(asked, request{mod.Path, mod.Version, dir})
			mu.Unlock()
			switch {
			case dir == "types":
				return map[string][]byte{"types.go": []byte(modeFile), "bad.go": []byte("func {")}, nil
			case fail:
				return nil, errors.New("unavailable")
			default:
				return map[string][]byte{"other.go": []byte("package other\nconst Word = \"o\"\n")}, nil
			}
		}
	}
	names := []string{"exact", "fold", "direct", "values", "slice", "nothing", "plain", "recursive", "generic", "unlisted", "absent"}
	want := map[string][]Limit{
		"exact":  {{Kind: "enum", Values: []string{"a", "b"}}},
		"fold":   {{Kind: "enum", Values: []string{"a", "b"}, IgnoreCase: true}},
		"direct": {{Kind: "enum", Values: []string{"a", "b"}, IgnoreCase: true}},
		"values": {{Kind: "enum", Values: []string{"a", "b"}}},
		"slice":  {{Kind: "enum", Values: []string{"a", "o"}}},
	}
	for _, fail := range []bool{false, true} {
		asked = nil
		got, partial, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"x_thing": names}, fetch(fail))
		if err != nil || partial != fail {
			t.Fatal(partial, err)
		}
		slices.SortFunc(asked, func(a, b request) int { return strings.Compare(a.dir, b.dir) })
		if !slices.Equal(asked, []request{{"example.com/sdk", "v1.0.0", "other"}, {"example.com/sdk/service/x", "v1.2.0", "types"}}) {
			t.Fatal(asked)
		}
		if fail {
			delete(want, "slice")
		}
		if !reflect.DeepEqual(got["x_thing"].Limits, want) {
			t.Fatalf("got %+v\nwant %+v", got["x_thing"].Limits, want)
		}
	}
	// Without a way to read dependencies their lists are unknown.
	got, partial, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"x_thing": names}, nil)
	if err != nil || partial || len(got["x_thing"].Limits) != 0 {
		t.Fatal(got, partial, err)
	}
}
