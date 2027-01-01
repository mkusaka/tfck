package provider

import (
	"go/ast"
	"go/token"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// sourceScope resolves the names in an expression. The body of a helper such
// as ValidateEnum(values) refers to what its caller passed.
type sourceScope struct {
	file   *sourceFile
	params map[string]sourceValue
}

type sourceValue struct {
	expr ast.Expr
	in   sourceScope
}

const validationPackage = "github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"

// variable follows a parameter or a variable of a package. A name that is also
// local to some function of the file is left alone.
func (s *providerSource) variable(sc sourceScope, e ast.Expr) (sourceValue, bool) {
	switch x := e.(type) {
	case *ast.Ident:
		if v, ok := sc.params[x.Name]; ok {
			return v, true
		}
		if sc.file.locals[x.Name] {
			return sourceValue{}, false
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
	return sourceValue{}, false
}

func (s *providerSource) texts(sc sourceScope, e ast.Expr, depth int) (out []string, ok bool) {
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

func (s *providerSource) text(sc sourceScope, e ast.Expr) (string, bool) {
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

func (s *providerSource) integer(sc sourceScope, e ast.Expr) (int64, bool) {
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

// limits reads a ValidateFunc made of the validators of the plugin SDK. Of a
// conjunction it keeps the parts that it understands.
func (s *providerSource) limits(sc sourceScope, e ast.Expr, depth int) []Constraint {
	if depth > 6 {
		return nil
	}
	helper := func(e ast.Expr) string {
		if sel, ok := e.(*ast.SelectorExpr); ok {
			if alias, ok := sel.X.(*ast.Ident); ok && !sc.file.locals[alias.Name] && sc.file.imports[alias.Name] == validationPackage {
				return sel.Sel.Name
			}
		}
		return ""
	}
	bounded := func(kind string, lower, upper ast.Expr) []Constraint {
		c := Constraint{Kind: kind, Min: math.MinInt64, Max: math.MaxInt64}
		if kind == "length_range" {
			c.Min = 0
		}
		ok := true
		if lower != nil {
			c.Min, ok = s.integer(sc, lower)
		}
		if upper != nil && ok {
			c.Max, ok = s.integer(sc, upper)
		}
		if !ok || c.Min > c.Max {
			return nil
		}
		return []Constraint{c}
	}
	switch helper(e) {
	case "IsPortNumber":
		return []Constraint{{Kind: "integer_range", Min: 1, Max: 65535}}
	case "StringIsNotEmpty":
		return []Constraint{{Kind: "length_range", Min: 1, Max: math.MaxInt64}}
	}
	if x, ok := e.(*ast.Ident); ok {
		if v, ok := sc.params[x.Name]; ok {
			return s.limits(v.in, v.expr, depth+1)
		}
	}
	call, ok := e.(*ast.CallExpr)
	if !ok || call.Ellipsis != token.NoPos {
		return nil
	}
	name, args := helper(call.Fun), call.Args
	switch {
	case name == "":
	case name == "All" || name == "AllDiag":
		var out []Constraint
		for _, a := range args {
			out = append(out, s.limits(sc, a, depth+1)...)
		}
		return out
	case name == "ToDiagFunc" && len(args) == 1:
		return s.limits(sc, args[0], depth+1)
	case name == "StringInSlice" && len(args) == 2:
		fold, ok := args[1].(*ast.Ident)
		if values, listed := s.texts(sc, args[0], 0); ok && listed && (fold.Name == "true" || fold.Name == "false") {
			return []Constraint{{Kind: "enum", Values: values, IgnoreCase: fold.Name == "true"}}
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
			return []Constraint{{Kind: "enum", Values: values}}
		}
	case name == "IntBetween" && len(args) == 2:
		return bounded("integer_range", args[0], args[1])
	case name == "IntAtLeast" && len(args) == 1:
		return bounded("integer_range", args[0], nil)
	case name == "IntAtMost" && len(args) == 1:
		return bounded("integer_range", nil, args[0])
	case name == "StringLenBetween" && len(args) == 2:
		return bounded("length_range", args[0], args[1])
	case name == "StringMatch" && len(args) == 2:
		if compile, ok := args[0].(*ast.CallExpr); ok && len(compile.Args) == 1 {
			if sel, ok := compile.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "MustCompile" {
				if text, ok := s.text(sc, compile.Args[0]); ok && text != "" {
					if _, err := regexp.Compile(text); err == nil {
						return []Constraint{{Kind: "regex", Pattern: text}}
					}
				}
			}
		}
	}
	if name != "" {
		return nil
	}
	if fun, typ := typeArgument(call.Fun); typ != nil && len(args) == 0 {
		if found, fold := s.enumValidator(s.callee(sc.file, &ast.CallExpr{Fun: fun}), 0); found {
			if values := s.valuesOf(sc, typ); len(values) > 0 {
				return []Constraint{{Kind: "enum", Values: values, IgnoreCase: fold}}
			}
		}
		return nil
	}
	// A helper of the provider itself.
	callee := s.callee(sc.file, call)
	if callee == nil || callee.decl.Body == nil || len(callee.decl.Body.List) != 1 {
		return nil
	}
	ret, ok := callee.decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	inner := sourceScope{callee.file, map[string]sourceValue{}}
	i := 0
	for _, field := range callee.decl.Type.Params.List {
		if _, variadic := field.Type.(*ast.Ellipsis); variadic {
			return nil
		}
		for _, name := range field.Names {
			if i < len(args) {
				inner.params[name.Name] = sourceValue{args[i], sc}
			}
			i++
		}
	}
	if i != len(args) {
		return nil
	}
	return s.limits(inner, ret.Results[0], depth+1)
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
func argumentGroups(name string, groups map[string][]string) (out []Constraint, subjects []string) {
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
				out, subjects = append(out, Constraint{Kind: "required_with", Fields: []string{name}}), append(subjects, peer)
			}
		default:
			kinds := map[string]string{"ConflictsWith": "conflicts_with", "ExactlyOneOf": "exactly_one_of", "AtLeastOneOf": "at_least_one_of"}
			out, subjects = append(out, Constraint{Kind: kinds[kind], Fields: peers}), append(subjects, name)
		}
	}
	return out, subjects
}

// addLimits records the limits of one argument, each group once.
func (a *ArgumentFacts) addLimits(path string, f sourceField) {
	add := func(path string, c Constraint) {
		if a.Limits == nil {
			a.Limits = map[string][]Constraint{}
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

// WithSource adds what the source of the locked providers says about values.
// A live provider or a reviewed catalog takes precedence.
func (r *Registry) WithSource(facts SourceFacts) {
	r.source, r.sourced, r.sourceVersions = facts.Types, new(sync.Map), facts.Versions
}

// KnownInPlan reports whether a provider can compute a result during planning.
// Only its source tells. Without it, this is assumed of collections of objects:
// aws_acm_certificate.domain_validation_options is the usual for_each argument.
func (r *Registry) KnownInPlan(resource, attribute string) bool {
	key := qualifiedResource(resource)
	address, _ := resourceParts(key)
	if slices.Contains(r.facts(key).Planned, attribute) {
		return true
	}
	if r.sourceVersions[address] != "" {
		return false
	}
	t := r.Type(resource)
	if !t.IsObjectType() || !t.HasAttribute(attribute) {
		return false
	}
	t = t.AttributeType(attribute)
	return t.IsCollectionType() && t.ElementType().IsObjectType()
}

// limited copies a block with the limits of its fields. Groups stay behind if
// one of their members is a block, whose presence is not known here.
func (b *block) limited(prefix string, limits map[string][]Constraint) *block {
	out := *b
	out.fields = make(map[string]field, len(b.fields))
	for name, f := range b.fields {
		path := prefix + name
		for _, c := range limits[path] {
			if len(c.Fields) == 0 {
				if c.Kind == "regex" {
					c.pattern, _ = regexp.Compile(c.Pattern)
				}
				if c.Kind != "regex" || c.pattern != nil {
					f.limits = append(slices.Clip(f.limits), c)
				}
				continue
			}
			if prefix == "" && !slices.ContainsFunc(append([]string{name}, c.Fields...), func(name string) bool {
				member, ok := b.fields[name]
				return !ok || member.nested != nil
			}) {
				if out.groups == nil {
					out.groups = map[string][]Constraint{}
				}
				out.groups[name] = append(out.groups[name], c)
			}
		}
		if f.nested != nil && strings.Count(path, ".") < 12 {
			f.nested = f.nested.limited(path+".", limits)
		}
		out.fields[name] = f
	}
	return &out
}
