package source

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"reflect"
	"testing"
)

func schema2Declare(t testing.TB, s *reader, dir, code string, imports map[string]string) *goFile {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "schema.go", "package example\n"+code, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	file := &goFile{dir: dir, syntax: f, imports: imports, locals: localNames(f)}
	s.declare(file)
	return file
}

func TestValidatorResolution(t *testing.T) {
	s := &reader{module: "example.com/provider", packages: map[string]*goPackage{}}
	schema2Declare(t, s, "choices", `
const A = "a"
var Names = []string{A, "b"}
type Choice string
func (Choice) Values() []Choice { return []Choice{ "a", "b" } }
`, nil)
	file := schema2Declare(t, s, ".", `
var labels = choices.Names
var v0 = []string{"a", "b"}
var v1 = v0
var v2 = v1
var v3 = v2
var v4 = v3
var v5 = v4
var v6 = v5
func aliasParam(choices replacement) any { return validation.StringInSlice(choices.Names, false) }
func aliasResult() (choices replacement) { return }
func aliasLocal() { choices := replacement{}; _ = choices }
func aliasRange() { for _, choices := range providers { _ = choices } }
func aliasVar() { var choices replacement; _ = choices }
func manySteps(a []string) any { track(a); return validation.StringInSlice(a, false) }
func noReturn(a []string) { validation.StringInSlice(a, false) }
func manyResults(a []string) (any, error) { return validation.StringInSlice(a, false), nil }
func asStrings[T ~string](xs ...T) []string { return convert(xs) }
func withPrefix[T ~string](p T, xs ...T) []string { return convertWithPrefix(p, xs) }
func runtimeList(x string) []string { return []string{x} }
func onlyNumbers[T ~string]() []int { return nil }
func array[T ~string]() [1]string { return [1]string{"x"} }
func pair[T ~string]() ([]string, error) { return nil, nil }
func noResult[T ~string]() {}
func qualified[T ~string]() []other.String { return nil }
func values[T ~string]() []string { return nil }
func withArg[T ~string](x string) []string { return []string{x} }
func enum[T ~string](fold bool) any { return validation.StringInSlice(values[T](), fold) }
func strict[T ~string]() any { return enum[T](false) }
func fold[T ~string]() any { return enum[T](true) }
func nested[T ~string]() any { return validation.All(strict[T](), fold[T]()) }
func reversed[T ~string]() any { return validation.All(fold[T](), strict[T](), fold[T]()) }
func wrongHelper[T ~string]() any { return other.StringInSlice(values[T](), false) }
func wrongMethod[T ~string]() any { return validation.StringNotInSlice(values[T](), false) }
func wrongList[T ~string]() any { return validation.StringInSlice(withArg[T]("fixed"), false) }
func wrongArity[T ~string]() any { return validation.StringInSlice(values[T]()) }
func badReceiver[T ~string]() any { return decoder().StringInSlice(values[T](), false) }
func literalList[T ~string]() any { return validation.StringInSlice([]string{"fixed"}, false) }
func ordinaryCall[T ~string]() any { return makeValidator(values[T](), false) }
func order[T ~string]() any { return validation.All(validation.StringInSlice(values[T](), true), validation.StringInSlice(values(), true)) }
func recursion[T ~string]() any { return recursion[T]() }
func unknown[T ~string]() any { return missing[T]() }
func assembly[T ~string]() any
func d1[T ~string]() any { return d2[T]() }
func d2[T ~string]() any { return d3[T]() }
func d3[T ~string]() any { return strict[T]() }
func d0[T ~string]() any { return d1[T]() }
`, map[string]string{"choices": "example.com/provider/choices", "validation": validationPackage})
	enum := func(fold bool) []Limit { return []Limit{{Kind: "enum", Values: []string{"a", "b"}, IgnoreCase: fold}} }
	cases := map[string][]Limit{
		`strict[choices.Choice]()`:                           nil, // The alias is shadowed in this file.
		`validation.StringInSlice(labels, false)`:            nil,
		`validation.StringInSlice(v5, false)`:                enum(false),
		`validation.StringInSlice(v6, false)`:                nil,
		`validation.StringInSlice(runtimeList("a"), false)`:  nil,
		`validation.StringInSlice(asStrings("a"...), false)`: nil,
		`validation.All(validation.All(validation.All(validation.All(validation.All(validation.All(validation.IsPortNumber))))))`: {{Kind: "integer_range", Min: 1, Max: 65535}},
		`validation.StringInSlice(choices.Names, false)`:                   nil,
		`validation.StringInSlice([]string{choices.A}, false)`:             nil,
		`validation.IntAtLeast(-limit)`:                                    nil,
		`validation.IntAtLeast(999999999999999999999999999)`:               nil,
		`validation.IntAtLeast(1.0)`:                                       nil,
		`newValidation().IsPortNumber`:                                     nil,
		`other.IsPortNumber`:                                               nil,
		`validation.All([]any{validation.IsPortNumber}...)`:                nil,
		`validation.StringInSlice(asStrings[string]("a", "b"), false)`:     enum(false),
		`validation.StringInSlice(asStrings("a", "b"), false)`:             enum(false),
		`validation.StringInSlice(asStrings([]string{"a"}...), false)`:     nil,
		`validation.StringInSlice(withPrefix("a", "b"), false)`:            nil,
		`validation.StringInSlice(asStrings[string](), false)`:             nil,
		`validation.StringInSlice([]string{otherConversion("a")}, false)`:  nil,
		`validation.StringInSlice([]string{string()}, false)`:              nil,
		`validation.StringInSlice([]string{decoder().String("a")}, false)`: nil,
		`validation.StringInSlice([]string{decoder().Name}, false)`:        nil,
		`validation.StringInSlice(decoder().Names, false)`:                 nil,
		`manySteps([]string{"a"})`:                                         nil,
		`noReturn([]string{"a"})`:                                          nil,
		`manyResults([]string{"a"})`:                                       nil,
	}
	for _, f := range []string{"onlyNumbers", "array", "pair", "noResult", "qualified"} {
		cases[fmt.Sprintf("validation.StringInSlice(%s[T](), false)", f)] = nil
	}
	for expr, want := range cases {
		e, err := parser.ParseExpr(expr)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.limits(scope{file: file}, e, 0); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, want %+v", expr, got, want)
		}
	}

	for fn, want := range map[string][]Limit{
		"strict": enum(false), "fold": enum(true), "nested": enum(false), "reversed": enum(false), "order": enum(true),
		"d1": enum(false), "d0": nil, "wrongHelper": nil, "wrongMethod": nil, "wrongList": nil, "wrongArity": nil,
		"badReceiver": nil, "literalList": nil, "ordinaryCall": nil, "recursion": nil, "unknown": nil, "assembly": nil, "missing": nil,
	} {
		for typ, valid := range map[string]bool{"dep.Choice": true, "factory().Choice": false, "unknown.Choice": false} {
			other := *file
			other.imports = map[string]string{"dep": "example.com/provider/choices", "validation": validationPackage}
			e, err := parser.ParseExpr(fn + "[" + typ + "]()")
			if err != nil {
				t.Fatal(err)
			}
			expected := want
			if !valid {
				expected = nil
			}
			if got := s.limits(scope{file: &other}, e, 0); !reflect.DeepEqual(got, expected) {
				t.Errorf("%s[%s]: got %+v, want %+v", fn, typ, got, expected)
			}
		}
	}
}

func TestListedEnumValues(t *testing.T) {
	s := &reader{packages: map[string]*goPackage{}}
	file := schema2Declare(t, s, ".", `
func Values() []string { return []string{"not a method"} }
type Choice string
func (Choice) Values() []Choice { return []Choice{"on", "off"} }
type Number int
func (Number) Values() []Number { return []Number{'a'} }
type Runtime string
func (Runtime) Values() []Runtime { return available() }
type Fallible string
func (Fallible) Values() ([]Fallible, error) { return []Fallible{"on", "off"}, nil }
`, nil)
	for name, want := range map[string][]string{"Choice": {"on", "off"}, "Number": nil, "Runtime": nil, "Fallible": nil} {
		if got := s.valuesOf(scope{file: file}, ast.NewIdent(name)); !reflect.DeepEqual(got, want) {
			t.Errorf("values of %s: got %v, want %v", name, got, want)
		}
	}
}

func TestLocalNames(t *testing.T) {
	s := &reader{packages: map[string]*goPackage{}}
	f := schema2Declare(t, s, ".", `
var global int
func example(param int) (result int) {
	var local int
	x := func(arg int) (returned int) { return arg }
	for key, value := range []int{1} { result += x(key) + value }
	global = local
	return
}
`, nil)
	want := map[string]bool{"param": true, "result": true, "local": true, "x": true, "arg": true, "returned": true, "key": true, "value": true}
	if !reflect.DeepEqual(f.locals, want) {
		t.Fatalf("locals: got %v, want %v", f.locals, want)
	}
}

func TestValidatorShadowingAndGroups(t *testing.T) {
	s := &reader{packages: map[string]*goPackage{}}
	file := schema2Declare(t, s, ".", `func shadow(validation replacement) any { return validation.IsPortNumber }`, map[string]string{"validation": validationPackage})
	e, err := parser.ParseExpr(`shadow(replacement{})`)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.limits(scope{file: file}, e, 0); len(got) != 0 {
		t.Fatalf("local validation name resolved to SDK: %+v", got)
	}
	f := Facts{}
	for _, entry := range []struct{ name, kind, peer string }{
		{"a", "ConflictsWith", "b"}, {"c", "ConflictsWith", "a"},
		{"a", "ExactlyOneOf", "b"}, {"b", "ExactlyOneOf", "a"},
	} {
		f.addLimits(entry.name, argument{groups: []argumentGroup{{kind: entry.kind, names: []string{entry.peer}}}}, "", func(string) bool { return true })
	}
	want := map[string][]Limit{
		"a": {{Kind: "conflicts_with", Fields: []string{"b"}}, {Kind: "exactly_one_of", Fields: []string{"b"}}},
		"c": {{Kind: "conflicts_with", Fields: []string{"a"}}},
	}
	if !reflect.DeepEqual(f.Limits, want) {
		t.Fatalf("group limits: got %+v, want %+v", f.Limits, want)
	}
}

func TestIntegerExpressions(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 9))
	s := &reader{}
	for range 96 {
		a, b, c := r.Int64N(1<<15), r.Int64N(1<<15), r.Int64N(1<<15)
		expr := fmt.Sprintf("-((%#x + %#o) * %d - 0b10)", a, b, c)
		e, err := parser.ParseExpr(expr)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := s.integer(scope{}, e)
		if want := -((a+b)*c - 2); !ok || got != want {
			t.Fatalf("%s: got %d, %v; want %d", expr, got, ok, want)
		}
	}
}

func FuzzValidatorExpression(f *testing.F) {
	for _, seed := range []string{`validation.IsPortNumber`, `validation.IntBetween(-2, 5*8)`, `validation.StringInSlice([]string{"low", "high"}, true)`, `validation.StringMatch(regexp.MustCompile("^x"), "")`, `-0x80`, `1*2+3`, `1.5`, `"quoted"`, `[]string{"a"}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 1024 {
			return
		}
		e, err := parser.ParseExpr(input)
		if err != nil {
			return
		}
		s := &reader{packages: map[string]*goPackage{".": {}}}
		sc := scope{file: &goFile{dir: ".", imports: map[string]string{"validation": validationPackage}}}
		for _, limit := range s.limits(sc, e, 0) {
			if limit.Min > limit.Max {
				t.Fatalf("reversed limit: %+v", limit)
			}
		}
		if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.INT {
			want, fits := constant.Int64Val(constant.MakeFromLiteral(lit.Value, token.INT, 0))
			if got, ok := s.integer(sc, e); ok != fits || ok && got != want {
				t.Fatalf("integer %q: got %d,%t; want %d,%t", input, got, ok, want, fits)
			}
		}
		_, _ = s.texts(sc, e, 0)
		_ = s.defaultValue(sc.file, e)
	})
}
