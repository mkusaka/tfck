package source

import (
	"go/ast"
	"go/token"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// scope resolves the names in an expression. The body of a helper such
// as ValidateEnum(values) refers to what its caller passed.
type scope struct {
	file   *goFile
	params map[string]literalValue
}

type literalValue struct {
	expr ast.Expr
	in   scope
}

const (
	validationPackage = "github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
	frameworkPackages = "github.com/hashicorp/terraform-plugin-framework"
	frameworkHelpers  = frameworkPackages + "-validators/"
)

// variable follows a parameter or a variable of a package. A name that is also
// local to some function of the file is left alone.
func (s *reader) variable(sc scope, e ast.Expr) (literalValue, bool) {
	switch x := e.(type) {
	case *ast.Ident:
		if v, ok := sc.params[x.Name]; ok {
			return v, true
		}
		if sc.file.locals[x.Name] {
			return literalValue{}, false
		}
		v, ok := s.packages[sc.file.dir].vars[x.Name]
		return v, ok
	case *ast.SelectorExpr:
		if alias, ok := x.X.(*ast.Ident); ok && !sc.file.locals[alias.Name] {
			if p := s.imported(sc.file, alias.Name); p != nil {
				v, ok := p.vars[x.Sel.Name]
				return v, ok
			}
		}
	}
	return literalValue{}, false
}

func (s *reader) texts(sc scope, e ast.Expr, depth int) (out []string, ok bool) {
	if v, found := s.variable(sc, e); found && depth < 6 {
		return s.texts(v.in, v.expr, depth+1)
	}
	if call, ok := e.(*ast.CallExpr); ok && call.Ellipsis == token.NoPos {
		fun, typ := typeArgument(call.Fun)
		callee := s.callee(sc.file, &ast.CallExpr{Fun: fun})
		if !returnsStrings(callee) {
			return nil, false
		}
		if typ != nil && len(call.Args) == 0 { // Values[T]()
			out = s.valuesOf(sc, typ)
			return out, len(out) > 0
		}
		// Slice(A, B) converts constants.
		params := callee.decl.Type.Params.List
		if len(params) != 1 || len(call.Args) == 0 {
			return nil, false
		}
		if _, variadic := params[0].Type.(*ast.Ellipsis); !variadic {
			return nil, false
		}
		for _, e := range call.Args {
			text, ok := s.text(sc, e)
			if !ok {
				return nil, false
			}
			out = append(out, text)
		}
		return out, true
	}
	x, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	if _, ok := x.Type.(*ast.ArrayType); !ok {
		return nil, false
	}
	for _, e := range x.Elts {
		text, ok := s.text(sc, e)
		if !ok {
			return nil, false
		}
		out = append(out, text)
	}
	return out, len(out) > 0
}

func (s *reader) text(sc scope, e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		text, err := strconv.Unquote(x.Value)
		return text, err == nil && x.Kind == token.STRING
	case *ast.Ident:
		if v, ok := sc.params[x.Name]; ok {
			return s.text(v.in, v.expr)
		}
		if !sc.file.locals[x.Name] {
			text, ok := s.packages[sc.file.dir].consts[x.Name]
			return text, ok
		}
	case *ast.SelectorExpr:
		if alias, ok := x.X.(*ast.Ident); ok && !sc.file.locals[alias.Name] {
			if p := s.imported(sc.file, alias.Name); p != nil {
				text, ok := p.consts[x.Sel.Name]
				return text, ok
			}
		}
	case *ast.CallExpr:
		if name, ok := x.Fun.(*ast.Ident); ok && name.Name == "string" && len(x.Args) == 1 {
			return s.text(sc, x.Args[0])
		}
	}
	return "", false
}

func (s *reader) integer(sc scope, e ast.Expr) (int64, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		n, err := strconv.ParseInt(x.Value, 0, 64)
		return n, err == nil && x.Kind == token.INT
	case *ast.UnaryExpr:
		n, ok := s.integer(sc, x.X)
		return -n, ok && x.Op == token.SUB
	case *ast.ParenExpr:
		return s.integer(sc, x.X)
	case *ast.BinaryExpr:
		a, ok := s.integer(sc, x.X)
		b, ok2 := s.integer(sc, x.Y)
		if !ok || !ok2 || a < 0 || b < 0 || a > math.MaxInt32 || b > math.MaxInt32 {
			return 0, false
		}
		switch x.Op {
		case token.MUL:
			return a * b, true
		case token.ADD:
			return a + b, true
		case token.SUB:
			return a - b, true
		}
	case *ast.Ident:
		if v, ok := sc.params[x.Name]; ok {
			return s.integer(v.in, v.expr)
		}
	}
	return 0, false
}

// helperName names a validator of the SDK, such as IntBetween, or of the
// framework, such as int64validator.Between.
func helperName(sc scope, e ast.Expr) string {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	alias, ok := sel.X.(*ast.Ident)
	if !ok || sc.file.locals[alias.Name] {
		return ""
	}
	target := sc.file.imports[alias.Name]
	if kind, ok := strings.CutPrefix(target, frameworkHelpers); ok {
		return kind + "." + sel.Sel.Name
	} else if target == validationPackage {
		return sel.Sel.Name
	}
	return ""
}

// elementLimits reads listvalidator.ValueStringsAre(...) and its like.
func (s *reader) elementLimits(sc scope, e ast.Expr) (out []Limit) {
	call, ok := e.(*ast.CallExpr)
	if !ok || call.Ellipsis != token.NoPos {
		return nil
	}
	switch kind, name, _ := strings.Cut(helperName(sc, call.Fun), "."); {
	case kind != "listvalidator" && kind != "setvalidator" && kind != "mapvalidator":
	case name == "ValueStringsAre" || name == "ValueInt64sAre" || name == "ValueInt32sAre":
		for _, a := range call.Args {
			out = append(out, s.limits(sc, a, 0)...)
		}
	}
	return out
}

// blockCount reads how many blocks the validators of a nested block permit.
// The framework hides this from the schema. Except for IsRequired, they accept
// that there is none.
func (s *reader) blockCount(sc scope, validators []ast.Expr) []Limit {
	c := Limit{Kind: "block_count"}
	required, least := false, int64(1)
	for _, v := range validators {
		call, ok := v.(*ast.CallExpr)
		if !ok {
			continue
		}
		kind, name, _ := strings.Cut(helperName(sc, call.Fun), ".")
		if kind != "listvalidator" && kind != "setvalidator" {
			continue
		}
		var n []int64
		for _, a := range call.Args {
			if i, ok := s.integer(sc, a); ok {
				n = append(n, i)
			}
		}
		if len(n) != len(call.Args) {
			continue
		}
		lower, upper := int64(0), int64(0)
		switch {
		case name == "IsRequired":
			required = true
		case name == "SizeAtLeast" && len(n) == 1:
			lower = n[0]
		case name == "SizeAtMost" && len(n) == 1:
			upper = n[0]
		case name == "SizeBetween" && len(n) == 2:
			lower, upper = n[0], n[1]
		}
		least = max(least, lower)
		if upper > 0 && (c.Max == 0 || upper < c.Max) {
			c.Max = upper
		}
	}
	if required || least > 1 {
		c.Min, c.Optional = least, !required
	}
	if c.Min == 0 && c.Max == 0 || c.Max != 0 && c.Min > c.Max {
		return nil
	}
	return []Limit{c}
}

// frameworkGroup reads a validator that relates arguments of one level, such as
// stringvalidator.ConflictsWith(path.MatchRoot("name")).
func (s *reader) frameworkGroup(f *goFile, e ast.Expr) (kind string, names []string) {
	call, ok := e.(*ast.CallExpr)
	if !ok || call.Ellipsis != token.NoPos || len(call.Args) == 0 {
		return "", nil
	}
	_, name, _ := strings.Cut(helperName(scope{file: f}, call.Fun), ".")
	kind = map[string]string{"ConflictsWith": "ConflictsWith", "Conflicting": "ConflictsWith", "ExactlyOneOf": "ExactlyOneOf", "AtLeastOneOf": "AtLeastOneOf", "AlsoRequires": "RequiredWith"}[name]
	if kind == "" {
		return "", nil
	}
	for _, a := range call.Args {
		name := s.rootName(f, a)
		if name == "" {
			return "", nil
		}
		names = append(names, name)
	}
	return kind, names
}

// rootName reads path.MatchRoot("name") and, for a top-level argument, the
// equivalent path.MatchRelative().AtParent().AtName("name").
func (s *reader) rootName(f *goFile, e ast.Expr) string {
	var steps []string
	var arg ast.Expr
	for {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			break
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		steps = append(steps, sel.Sel.Name)
		if len(steps) == 1 && len(call.Args) == 1 {
			arg = call.Args[0]
		} else if len(call.Args) != 0 {
			return ""
		}
		e = sel.X
	}
	alias, ok := e.(*ast.Ident)
	if !ok || arg == nil || f.locals[alias.Name] || f.imports[alias.Name] != frameworkPackages+"/path" {
		return ""
	}
	if text := strings.Join(steps, " "); text != "MatchRoot" && text != "AtName AtParent MatchRelative" {
		return ""
	}
	return s.name(f, arg)
}

// configGroups reads the ConfigValidators method of a file, where the framework
// relates arguments of the whole resource. Several methods are ambiguous. The
// framework ignores a method of a data source that returns validators for
// resources, and the reverse.
func (s *reader) configGroups(f *goFile, data bool) (out []argumentGroup) {
	kind := "resource"
	if data {
		kind = "datasource"
	}
	found := false
	for _, d := range f.syntax.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Name.Name != "ConfigValidators" {
			continue
		}
		if found || fn.Body == nil || len(fn.Body.List) != 1 {
			return nil
		}
		found = true
		if !returnsListOf(f, fn, frameworkPackages+"/"+kind) {
			return nil
		}
		ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return nil
		}
		list, ok := ret.Results[0].(*ast.CompositeLit)
		if !ok {
			return nil
		}
		for _, e := range list.Elts {
			if kind, names := s.frameworkGroup(f, e); len(names) > 1 {
				out = append(out, argumentGroup{kind, names})
			}
		}
	}
	return out
}

// returnsListOf reports whether the only result is a list of a type from a package.
func returnsListOf(f *goFile, fn *ast.FuncDecl, target string) bool {
	if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
		return false
	}
	list, ok := fn.Type.Results.List[0].Type.(*ast.ArrayType)
	if !ok {
		return false
	}
	sel, ok := list.Elt.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	alias, ok := sel.X.(*ast.Ident)
	return ok && f.imports[alias.Name] == target
}

type argumentGroup struct {
	kind  string
	names []string
}

// whole also reads 1.0. Endpoints with a fraction are rare and stay unread.
func (s *reader) whole(sc scope, e ast.Expr) (int64, bool) {
	if x, ok := e.(*ast.BasicLit); ok && x.Kind == token.FLOAT {
		f, err := strconv.ParseFloat(x.Value, 64)
		return int64(f), err == nil && f == math.Trunc(f) && f <= math.MaxInt32
	}
	return s.integer(sc, e)
}

// limits reads a ValidateFunc made of the validators of the plugin SDK. Of a
// conjunction it keeps the parts that it understands.
func (s *reader) limits(sc scope, e ast.Expr, depth int) []Limit {
	if depth > 6 {
		return nil
	}
	bounded := func(kind string, lower, upper ast.Expr) []Limit {
		c := Limit{Kind: kind, Min: math.MinInt64, Max: math.MaxInt64}
		if kind == "length_range" {
			c.Min = 0
		}
		ok := true
		number := s.integer
		if kind == "number_range" {
			number = s.whole
		}
		if lower != nil {
			c.Min, ok = number(sc, lower)
		}
		if upper != nil && ok {
			c.Max, ok = number(sc, upper)
		}
		if !ok || c.Min > c.Max {
			return nil
		}
		return []Limit{c}
	}
	switch helperName(sc, e) {
	case "IsPortNumber":
		return []Limit{{Kind: "integer_range", Min: 1, Max: 65535}}
	case "StringIsNotEmpty":
		return []Limit{{Kind: "length_range", Min: 1, Max: math.MaxInt64}}
	}
	if x, ok := e.(*ast.Ident); ok {
		if v, ok := sc.params[x.Name]; ok {
			return s.limits(v.in, v.expr, depth+1)
		}
	}
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return nil
	}
	name, args := helperName(sc, call.Fun), call.Args
	if name == "stringvalidator.OneOf" || name == "stringvalidator.OneOfCaseInsensitive" {
		list := ast.Expr(&ast.CompositeLit{Type: &ast.ArrayType{}, Elts: args})
		if call.Ellipsis != token.NoPos {
			list = args[0]
		}
		if values, ok := s.texts(sc, list, 0); ok {
			return []Limit{{Kind: "enum", Values: values, IgnoreCase: name != "stringvalidator.OneOf"}}
		}
		return nil
	}
	if call.Ellipsis != token.NoPos {
		return nil
	}
	if kind, short, ok := strings.Cut(name, "."); ok {
		// The framework has the same validators under other names.
		name = map[string]string{
			"stringvalidator All":           "All",
			"stringvalidator LengthBetween": "StringLenBetween",
			"stringvalidator LengthAtLeast": "StringLenAtLeast",
			"stringvalidator LengthAtMost":  "StringLenAtMost",
			"stringvalidator RegexMatches":  "StringMatch",
			"float64validator All":          "All",
			"float64validator Between":      "FloatBetween",
			"float64validator AtLeast":      "FloatAtLeast",
			"float64validator AtMost":       "FloatAtMost",
			"integer All":                   "All",
			"integer Between":               "IntBetween",
			"integer AtLeast":               "IntAtLeast",
			"integer AtMost":                "IntAtMost",
		}[strings.NewReplacer("int64validator", "integer", "int32validator", "integer").Replace(kind)+" "+short]
		if name == "" {
			return nil
		}
	}
	switch {
	case name == "":
	case name == "All" || name == "AllDiag":
		var out []Limit
		for _, a := range args {
			out = append(out, s.limits(sc, a, depth+1)...)
		}
		return out
	case name == "ToDiagFunc" && len(args) == 1:
		return s.limits(sc, args[0], depth+1)
	case name == "StringInSlice" && len(args) == 2:
		fold, ok := args[1].(*ast.Ident)
		if values, listed := s.texts(sc, args[0], 0); ok && listed && (fold.Name == "true" || fold.Name == "false") {
			return []Limit{{Kind: "enum", Values: values, IgnoreCase: fold.Name == "true"}}
		}
	case name == "IntInSlice" && len(args) == 1:
		if list, ok := args[0].(*ast.CompositeLit); ok && len(list.Elts) > 0 {
			var values []string
			for _, e := range list.Elts {
				n, ok := s.integer(sc, e)
				if !ok {
					return nil
				}
				values = append(values, strconv.FormatInt(n, 10))
			}
			return []Limit{{Kind: "enum", Values: values}}
		}
	case name == "IntBetween" && len(args) == 2:
		return bounded("integer_range", args[0], args[1])
	case name == "IntAtLeast" && len(args) == 1:
		return bounded("integer_range", args[0], nil)
	case name == "IntAtMost" && len(args) == 1:
		return bounded("integer_range", nil, args[0])
	case name == "FloatBetween" && len(args) == 2:
		return bounded("number_range", args[0], args[1])
	case name == "FloatAtLeast" && len(args) == 1:
		return bounded("number_range", args[0], nil)
	case name == "FloatAtMost" && len(args) == 1:
		return bounded("number_range", nil, args[0])
	case name == "StringLenBetween" && len(args) == 2:
		return bounded("length_range", args[0], args[1])
	case name == "StringLenAtLeast" && len(args) == 1:
		return bounded("length_range", args[0], nil)
	case name == "StringLenAtMost" && len(args) == 1:
		return bounded("length_range", nil, args[0])
	case name == "StringMatch" && len(args) == 2:
		if compile, ok := args[0].(*ast.CallExpr); ok && len(compile.Args) == 1 {
			if sel, ok := compile.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "MustCompile" {
				return s.pattern(sc, compile.Args[0])
			}
		}
	}
	if name != "" {
		return nil
	}
	if fun, typ := typeArgument(call.Fun); typ != nil && len(args) == 0 {
		if found, fold := s.enumValidator(s.callee(sc.file, &ast.CallExpr{Fun: fun}), 0); found {
			if values := s.valuesOf(sc, typ); len(values) > 0 {
				return []Limit{{Kind: "enum", Values: values, IgnoreCase: fold}}
			}
		}
		return nil
	}
	// A helper of the provider itself.
	callee := s.callee(sc.file, call)
	if callee == nil || callee.decl.Body == nil {
		return nil
	}
	switch callee.decl.Name.Name {
	case "StringMatch", "StringMatchDiag", "RegexMatches":
		// The provider's own version of the usual helper, which takes the text
		// of the pattern and compiles it later.
		params := callee.decl.Type.Params.List
		if len(args) == 2 && len(params) == 1 && len(params[0].Names) == 2 && typeName(params[0].Type) == "string" {
			return s.pattern(sc, args[0])
		}
	}
	if len(callee.decl.Body.List) != 1 {
		return nil
	}
	ret, ok := callee.decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	inner := scope{callee.file, map[string]literalValue{}}
	i := 0
	for _, field := range callee.decl.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			return nil
		}
		for _, name := range field.Names {
			if i < len(args) {
				inner.params[name.Name] = literalValue{args[i], sc}
			}
			i++
		}
	}
	if i != len(args) {
		return nil
	}
	return s.limits(inner, ret.Results[0], depth+1)
}

func (s *reader) pattern(sc scope, e ast.Expr) []Limit {
	text, ok := s.text(sc, e)
	if _, err := regexp.Compile(text); !ok || text == "" || err != nil {
		return nil
	}
	return []Limit{{Kind: "regex", Pattern: text}}
}

// localNames collects what functions of a file declare.
func localNames(f *ast.File) map[string]bool {
	out := map[string]bool{}
	names := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				out[name.Name] = true
			}
		}
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncType:
				names(x.Params)
				names(x.Results)
			case *ast.AssignStmt:
				if x.Tok == token.DEFINE {
					for _, left := range x.Lhs {
						if name, ok := left.(*ast.Ident); ok {
							out[name.Name] = true
						}
					}
				}
			case *ast.RangeStmt:
				for _, e := range []ast.Expr{x.Key, x.Value} {
					if name, ok := e.(*ast.Ident); ok {
						out[name.Name] = true
					}
				}
			case *ast.ValueSpec:
				for _, name := range x.Names {
					out[name.Name] = true
				}
			}
			return true
		})
	}
	return out
}

// argumentGroups turns the lists of a top-level argument into constraints.
// Paths into blocks are left out.
func argumentGroups(name string, groups map[string][]string) (out []Limit, subjects []string) {
	for _, kind := range slices.Sorted(maps.Keys(groups)) {
		var peers []string
		for _, peer := range groups[kind] {
			if strings.Contains(peer, ".") {
				peers = nil
				break
			}
			if peer != name && !slices.Contains(peers, peer) {
				peers = append(peers, peer)
			}
		}
		slices.Sort(peers)
		switch {
		case len(peers) == 0:
		case kind == "RequiredWith":
			for _, peer := range peers { // The catalog names the missing argument.
				out, subjects = append(out, Limit{Kind: "required_with", Fields: []string{name}}), append(subjects, peer)
			}
		default:
			kinds := map[string]string{"ConflictsWith": "conflicts_with", "ExactlyOneOf": "exactly_one_of", "AtLeastOneOf": "at_least_one_of"}
			out, subjects = append(out, Limit{Kind: kinds[kind], Fields: peers}), append(subjects, name)
		}
	}
	return out, subjects
}

// addLimits records the limits of one argument, each group once.
func (a *Facts) addLimits(path string, f argument) {
	add := func(path string, c Limit) {
		if a.Limits == nil {
			a.Limits = map[string][]Limit{}
		}
		a.Limits[path] = append(a.Limits[path], c)
	}
	for _, c := range f.limits {
		add(path, c)
	}
	if strings.Contains(path, ".") {
		return
	}
	groups, subjects := argumentGroups(path, f.groups)
	for i, c := range groups {
		repeated := false
		for _, peer := range c.Fields { // The peers often list each other.
			for _, other := range a.Limits[peer] {
				if other.Kind == c.Kind && c.Kind != "required_with" && slices.Contains(other.Fields, subjects[i]) {
					if c.Kind == "conflicts_with" {
						c.Fields = slices.DeleteFunc(slices.Clone(c.Fields), func(name string) bool { return name == peer })
					} else {
						repeated = repeated || len(other.Fields) == len(c.Fields)
					}
				}
			}
		}
		if !repeated && len(c.Fields) > 0 {
			add(subjects[i], c)
		}
	}
}
