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
	unread *bool // Set only while reading provider configuration validators.
}

func (sc scope) markUnread() {
	if sc.unread != nil {
		*sc.unread = true
	}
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
	if call, ok := e.(*ast.CallExpr); ok {
		if values := s.enumValues(sc, call); values != nil {
			return values, true
		}
		fun, typ := typeArgument(call.Fun)
		callee := s.callee(sc.file, &ast.CallExpr{Fun: fun})
		var name string
		if callee != nil {
			name = callee.decl.Name.Name
		} else if name = identName(fun); name != "append" {
			return nil, false
		}
		if name == "append" || name == "Append" || name == "AppendUnique" {
			// Append(Values[T](), "a", "b")
			if call.Ellipsis != token.NoPos || len(call.Args) == 0 {
				return nil, false
			}
			out, ok := s.texts(sc, call.Args[0], depth+1)
			if !ok || depth > 5 {
				return nil, false
			}
			out = slices.Clone(out)
			for _, e := range call.Args[1:] {
				text, ok := s.text(sc, e)
				if !ok {
					return nil, false
				}
				out = append(out, text)
			}
			return out, true
		}
		if !returnsStrings(callee) {
			return nil, false
		}
		if call.Ellipsis != token.NoPos { // Slice(T.Values("")...)
			if params := callee.decl.Type.Params.List; len(call.Args) == 1 && len(params) == 1 && callee.decl.Type.TypeParams != nil {
				if inner, ok := call.Args[0].(*ast.CallExpr); ok {
					values := s.enumValues(sc, inner)
					return values, values != nil
				}
			}
			return nil, false
		}
		if typ == nil && len(call.Args) == 0 && callee.decl.Type.TypeParams == nil && callee.decl.Body != nil && len(callee.decl.Body.List) == 1 && depth < 6 {
			// PossibleValues() returns a literal.
			if ret, ok := callee.decl.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
				return s.texts(scope{file: callee.file}, ret.Results[0], depth+1)
			}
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

// enumValues reads T("").Values() and the method expression T.Values("").
func (s *reader) enumValues(sc scope, call *ast.CallExpr) []string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Values" || call.Ellipsis != token.NoPos {
		return nil
	}
	typ := sel.X
	if value, ok := typ.(*ast.CallExpr); ok && len(call.Args) == 0 && len(value.Args) == 1 {
		typ = value.Fun
	} else if len(call.Args) != 1 {
		return nil
	}
	return s.valuesOf(sc, typ)
}

func (s *reader) text(sc scope, e ast.Expr) (string, bool) {
	if v, ok := s.variable(sc, e); ok {
		switch v.expr.(type) {
		case *ast.BasicLit, *ast.BinaryExpr:
			return s.text(v.in, v.expr)
		}
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		text, err := strconv.Unquote(x.Value)
		return text, err == nil && x.Kind == token.STRING
	case *ast.Ident:
		if v, ok := sc.params[x.Name]; ok {
			return s.text(v.in, v.expr)
		}
		if !sc.file.locals[x.Name] {
			if text, ok := s.packages[sc.file.dir].consts[x.Name]; ok {
				return text, true
			}
			if v, ok := s.packages[sc.file.dir].computed[x.Name]; ok {
				return s.text(v.in, v.expr)
			}
		}
	case *ast.SelectorExpr:
		if alias, ok := x.X.(*ast.Ident); ok && !sc.file.locals[alias.Name] {
			if p := s.imported(sc.file, alias.Name); p != nil {
				if text, ok := p.consts[x.Sel.Name]; ok {
					return text, true
				}
				if v, ok := p.computed[x.Sel.Name]; ok {
					return s.text(v.in, v.expr)
				}
			}
		}
	case *ast.ParenExpr:
		return s.text(sc, x.X)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			a, ok := s.text(sc, x.X)
			b, ok2 := s.text(sc, x.Y)
			return a + b, ok && ok2
		}
	case *ast.CallExpr:
		if name, ok := x.Fun.(*ast.Ident); ok && name.Name == "string" && len(x.Args) == 1 {
			return s.text(sc, x.Args[0])
		}
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && sc.file.imports[identName(sel.X)] == "fmt" && len(x.Args) > 0 && x.Ellipsis == token.NoPos {
			return s.formatted(sc, x.Args[0], x.Args[1:])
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
		if p := s.packages[sc.file.dir]; p != nil && !sc.file.locals[x.Name] {
			return s.constant(p, x.Name)
		}
	case *ast.SelectorExpr:
		if alias, ok := x.X.(*ast.Ident); ok && !sc.file.locals[alias.Name] {
			if p := s.imported(sc.file, alias.Name); p != nil {
				return s.constant(p, x.Sel.Name)
			}
		}
	}
	return 0, false
}

func (s *reader) constant(p *goPackage, name string) (int64, bool) {
	if v, ok := p.computed[name]; ok {
		return s.integer(v.in, v.expr)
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
	required, least, upper := s.sizes(sc, validators)
	least, c.Max = max(least, 1), upper
	if required || least > 1 {
		c.Min, c.Optional = least, !required
	}
	if c.Min == 0 && c.Max == 0 || c.Max != 0 && c.Min > c.Max {
		return nil
	}
	return []Limit{c}
}

// sizes reads the validators of a list or set that are about its length. A
// maximum of zero means that there is none.
func (s *reader) sizes(sc scope, validators []ast.Expr) (required bool, least, most int64) {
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
		if upper > 0 && (most == 0 || upper < most) {
			most = upper
		}
	}
	return required, least, most
}

// frameworkGroup reads a validator that relates arguments of one level, such as
// stringvalidator.ConflictsWith(path.MatchRoot("name")).
func (s *reader) frameworkGroup(f *goFile, e ast.Expr, nested, object bool) (kind string, names []string) {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return "", nil
	}
	args := call.Args
	if call.Ellipsis != token.NoPos {
		list, ok := args[len(args)-1].(*ast.CompositeLit)
		if !ok {
			return "", nil
		}
		args = append(slices.Clip(args[:len(args)-1]), list.Elts...)
	}
	helper, name, _ := strings.Cut(helperName(scope{file: f}, call.Fun), ".")
	if object && helper != "objectvalidator" {
		return "", nil
	}
	kind = map[string]string{"ConflictsWith": "ConflictsWith", "Conflicting": "ConflictsWith", "ExactlyOneOf": "ExactlyOneOf", "AtLeastOneOf": "AtLeastOneOf", "AlsoRequires": "RequiredWith"}[name]
	if kind == "" {
		return "", nil
	}
	for _, a := range args {
		name := s.groupName(f, a, nested, object)
		if name == "" {
			return "", nil
		}
		names = append(names, name)
	}
	return kind, names
}

// groupName reads only paths relative to the same object, or a top-level MatchRoot.
func (s *reader) groupName(f *goFile, e ast.Expr, nested, object bool) string {
	var steps []string
	var arg ast.Expr
	for {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			break
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || call.Ellipsis != token.NoPos || len(steps) == 3 {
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
	switch text := strings.Join(steps, " "); {
	case object && text == "AtName MatchRelative", !object && text == "AtName AtParent MatchRelative", !nested && !object && text == "MatchRoot":
		name, _ := s.text(scope{file: f}, arg)
		return name
	}
	return ""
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
			if kind, names := s.frameworkGroup(f, e, false, false); len(names) > 1 {
				out = append(out, argumentGroup{kind: kind, names: names})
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
	sdk   bool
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
func (s *reader) limits(sc scope, e ast.Expr, depth int) (out []Limit) {
	if sc.unread != nil {
		defer func() {
			if len(out) == 0 {
				sc.markUnread()
			}
		}()
	}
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
	case "StringIsEmpty":
		return []Limit{{Kind: "regex", Pattern: "^$"}}
	case "StringIsNotEmpty", "NoZeroValues":
		return []Limit{{Kind: "length_range", Min: 1, Max: math.MaxInt64}}
	case "StringIsNotWhiteSpace":
		return []Limit{{Kind: "regex", Pattern: `\S`}}
	case "IsUUID":
		return []Limit{{Kind: "regex", Pattern: "^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$"}}
	case "StringIsJSON":
		return []Limit{{Kind: "format", Pattern: "JSON"}}
	case "IsIPAddress", "IsIPv6Address": // The latter also accepts the older ones.
		return []Limit{{Kind: "format", Pattern: "IP address"}}
	case "IsIPv4Address":
		return []Limit{{Kind: "format", Pattern: "IPv4 address"}}
	case "IsCIDR":
		return []Limit{{Kind: "format", Pattern: "CIDR block"}}
	case "IsRFC3339Time":
		return []Limit{{Kind: "format", Pattern: "RFC 3339 time"}}
	case "StringIsBase64":
		return []Limit{{Kind: "format", Pattern: "base64"}}
	case "IsURLWithHTTPS":
		return []Limit{{Kind: "format", Pattern: "URL", Values: []string{"https"}}}
	case "IsURLWithHTTPorHTTPS":
		return []Limit{{Kind: "format", Pattern: "URL", Values: []string{"http", "https"}}}
	}
	if lit, ok := e.(*ast.FuncLit); ok {
		return s.checks(sc, lit.Type, lit.Body, depth+1)
	}
	if _, ok := e.(*ast.CallExpr); !ok {
		if v, ok := s.variable(sc, e); ok && helperName(sc, e) == "" { // var ValidName = validName()
			v.in.unread = sc.unread
			return s.limits(v.in, v.expr, depth+1)
		}
		if callee := s.callee(sc.file, &ast.CallExpr{Fun: e}); callee != nil {
			if x, ok := e.(*ast.Ident); !ok || sc.params[x.Name].expr == nil {
				return s.checks(scope{file: callee.file, unread: sc.unread}, callee.decl.Type, callee.decl.Body, depth+1)
			}
		}
	}
	if x, ok := e.(*ast.Ident); ok {
		if v, ok := sc.params[x.Name]; ok {
			v.in.unread = sc.unread
			return s.limits(v.in, v.expr, depth+1)
		}
	}
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return nil
	}
	name, args := helperName(sc, call.Fun), call.Args
	if name == "" {
		name = s.passedOn(s.callee(sc.file, call))
	}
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
	if limits := s.validatorLimits(s.callee(sc.file, call), depth+1, sc.unread); limits != nil {
		return limits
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
	case name == "Any" || name == "AnyDiag":
		return s.anyLimit(sc, args, depth+1)
	case name == "ToDiagFunc" && len(args) == 1:
		return s.limits(sc, args[0], depth+1)
	case name == "StringInSlice" && len(args) == 2:
		flag := args[1]
		if v, ok := sc.params[identName(flag)]; ok {
			flag = v.expr
		}
		fold, ok := flag.(*ast.Ident)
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
	case name == "IsCIDRNetwork" && len(args) == 2:
		if c := bounded("integer_range", args[0], args[1]); c != nil {
			return []Limit{{Kind: "format", Pattern: cidrNetwork, Min: c[0].Min, Max: c[0].Max}}
		}
	case name == "StringLenBetween" && len(args) == 2:
		return bounded("length_range", args[0], args[1])
	case name == "StringLenAtLeast" && len(args) == 1:
		return bounded("length_range", args[0], nil)
	case name == "StringLenAtMost" && len(args) == 1:
		return bounded("length_range", nil, args[0])
	case (name == "StringMatch" || name == "StringDoesNotMatch") && len(args) == 2:
		in, pattern := sc, args[0]
		for range 6 { // A variable, or a parameter of the provider's own helper.
			v, ok := s.variable(in, pattern)
			if !ok {
				break
			}
			in, pattern = v.in, v.expr
		}
		if compile, ok := pattern.(*ast.CallExpr); ok && len(compile.Args) == 1 {
			if sel, ok := compile.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "MustCompile" {
				return s.pattern(in, compile.Args[0], name == "StringDoesNotMatch")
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
	case "StringMatch", "StringMatchDiag", "RegexMatches", "StringDoesNotMatch", "StringDoesNotMatchDiag":
		// The provider's own version of the usual helper, which takes the text
		// of the pattern and compiles it later.
		params := callee.decl.Type.Params.List
		if len(args) == 2 && len(params) == 1 && len(params[0].Names) == 2 && typeName(params[0].Type) == "string" {
			return s.pattern(sc, args[0], strings.HasPrefix(callee.decl.Name.Name, "StringDoesNot"))
		}
	}
	statements := callee.decl.Body.List
	if len(statements) == 0 {
		return nil
	}
	ret, ok := statements[len(statements)-1].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	inner := scope{file: callee.file, params: map[string]literalValue{}, unread: sc.unread}
	i := 0
	for _, field := range callee.decl.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			i = max(i, len(args)) // What these do stays unknown.
			continue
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
	for _, stmt := range statements[:len(statements)-1] { // pattern := "^a"
		a, ok := stmt.(*ast.AssignStmt)
		if !ok || a.Tok != token.DEFINE || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
			return nil
		}
		inner = inner.with(identName(a.Lhs[0]), a.Rhs[0])
	}
	return s.limits(inner, ret.Results[0], depth+1)
}

// anyLimit joins alternatives. A value has to meet all limits of one of them, so
// one limit of each is enough to rule out the rest.
func (s *reader) anyLimit(sc scope, alternatives []ast.Expr, depth int) []Limit {
	var values, patterns []string
	for _, e := range alternatives {
		found := false
		limits := s.limits(sc, e, depth)
		if len(limits) > 1 {
			sc.markUnread()
		}
		for _, l := range limits {
			if found || l.Each || l.Optional {
				continue
			}
			switch {
			case l.Kind == "enum" && !l.IgnoreCase:
				found = true
				values = append(values, l.Values...)
				for _, v := range l.Values {
					patterns = append(patterns, "^"+regexp.QuoteMeta(v)+"$")
				}
			case l.Kind == "regex":
				found = true
				values = nil
				patterns = append(patterns, "(?:"+l.Pattern+")")
			}
		}
		if !found {
			return nil
		}
	}
	if len(values) == len(patterns) && len(values) > 0 {
		return []Limit{{Kind: "enum", Values: values}}
	}
	if len(patterns) == 0 {
		return nil
	}
	return []Limit{{Kind: "regex", Pattern: strings.Join(patterns, "|")}}
}

// with adds a local variable to a scope, which its value does not see.
func (sc scope) with(name string, e ast.Expr) scope {
	params := maps.Clone(sc.params)
	if params == nil {
		params = map[string]literalValue{}
	}
	params[name] = literalValue{e, sc}
	sc.params = params
	return sc
}

// formatted resolves fmt.Sprintf with texts and integers.
func (s *reader) formatted(sc scope, format ast.Expr, args []ast.Expr) (string, bool) {
	text, ok := s.text(sc, format)
	if !ok {
		return "", false
	}
	var out strings.Builder
	for {
		before, after, found := strings.Cut(text, "%")
		out.WriteString(before)
		if !found {
			return out.String(), len(args) == 0
		}
		if after == "" {
			return "", false
		}
		if after[0] == '%' {
			out.WriteByte('%')
			text = after[1:]
			continue
		}
		if len(args) == 0 {
			return "", false
		}
		value, isText := s.text(sc, args[0])
		if n, isNumber := s.integer(sc, args[0]); !isText && isNumber {
			value = strconv.FormatInt(n, 10)
		} else if !isText {
			return "", false
		}
		if after[0] != 'v' && after[0] != 's' && (after[0] != 'd' || isText) {
			return "", false
		}
		out.WriteString(value)
		args, text = args[1:], after[1:]
	}
}

func (s *reader) pattern(sc scope, e ast.Expr, rejects bool) []Limit {
	kind := "regex"
	if rejects {
		kind = "not_regex"
	}
	text, ok := s.text(sc, e)
	if _, err := regexp.Compile(text); !ok || text == "" || err != nil {
		return nil
	}
	return []Limit{{Kind: kind, Pattern: text}}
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

const noSDKPrefix = "\x00"

var groupKinds = map[string]string{
	"ConflictsWith": "conflicts_with", "ExactlyOneOf": "exactly_one_of", "AtLeastOneOf": "at_least_one_of", "RequiredWith": "required_with",
}

// groupPeers drops the whole group unless every path names a field of this
// object. A pairwise rule holds for the others all the same.
func groupPeers(names []string, pairwise bool, prefix string, member func(string) bool) []string {
	var peers []string
	for _, path := range names {
		name, ok := strings.CutPrefix(path, prefix)
		if !ok || name == "" || strings.Contains(name, ".") || !member(name) {
			if pairwise {
				continue
			}
			return nil
		}
		peers = append(peers, name)
	}
	slices.Sort(peers)
	return slices.Compact(peers)
}

func argumentGroups(name string, groups []argumentGroup, sdkPrefix string, member func(string) bool) (out []Limit, subjects []string) {
	for _, g := range groups {
		prefix := ""
		if g.sdk {
			if sdkPrefix == noSDKPrefix {
				continue
			}
			prefix = sdkPrefix
		}
		peers := slices.DeleteFunc(groupPeers(g.names, g.kind == "ConflictsWith" || g.kind == "RequiredWith", prefix, member), func(peer string) bool { return peer == name })
		if g.kind == "RequiredWith" {
			for _, peer := range peers { // The catalog names the missing argument.
				out, subjects = append(out, Limit{Kind: "required_with", Fields: []string{name}}), append(subjects, peer)
			}
		} else if len(peers) > 0 {
			out, subjects = append(out, Limit{Kind: groupKinds[g.kind], Fields: peers}), append(subjects, name)
		}
	}
	return out, subjects
}

// addLimits records the limits of one argument, each group once.
func (a *Facts) addLimits(path string, f argument, sdkPrefix string, member func(string) bool) {
	add := func(path string, c Limit) {
		if a.Limits == nil {
			a.Limits = map[string][]Limit{}
		}
		a.Limits[path] = append(a.Limits[path], c)
	}
	for _, c := range f.limits {
		add(path, c)
	}
	if len(f.groups) == 0 {
		return
	}
	at := strings.LastIndexByte(path, '.') + 1
	prefix, name := path[:at], path[at:]
	groups, subjects := argumentGroups(name, f.groups, sdkPrefix, member)
	for i, c := range groups {
		subject := subjects[i]
		c.Fields = slices.DeleteFunc(c.Fields, func(peer string) bool {
			if c.Kind != "conflicts_with" {
				return false
			}
			return slices.ContainsFunc(a.Limits[prefix+peer], func(other Limit) bool {
				return !other.Object && other.Kind == c.Kind && slices.Contains(other.Fields, subject)
			})
		})
		if len(c.Fields) == 0 || slices.ContainsFunc(a.Limits[prefix+subject], func(other Limit) bool {
			return !other.Object && other.Kind == c.Kind && slices.Equal(other.Fields, c.Fields)
		}) {
			continue
		}
		if c.Kind == "exactly_one_of" || c.Kind == "at_least_one_of" {
			if slices.ContainsFunc(c.Fields, func(peer string) bool {
				return slices.ContainsFunc(a.Limits[prefix+peer], func(other Limit) bool {
					return !other.Object && other.Kind == c.Kind && len(other.Fields) == len(c.Fields) && slices.Contains(other.Fields, subject) &&
						!slices.ContainsFunc(other.Fields, func(n string) bool { return n != subject && !slices.Contains(c.Fields, n) })
				})
			}) {
				continue
			}
		}
		add(prefix+subject, c)
	}
}

// passedOn names the SDK's validator behind a function of the provider that
// only passes on its list of arguments:
//
//	func All(validators ...Func) Func { return validation.All(validators...) }
func (s *reader) passedOn(f *goFunc) string {
	if f == nil || f.decl.Body == nil || len(f.decl.Body.List) != 1 || len(f.decl.Type.Params.List) != 1 || len(f.decl.Type.Params.List[0].Names) != 1 {
		return ""
	}
	ret, ok := f.decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return ""
	}
	call, ok := ret.Results[0].(*ast.CallExpr)
	if !ok || call.Ellipsis == token.NoPos || len(call.Args) != 1 || identName(call.Args[0]) != f.decl.Type.Params.List[0].Names[0].Name {
		return ""
	}
	return helperName(scope{file: f.file}, call.Fun)
}
