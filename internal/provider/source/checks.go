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
	"time"
)

// A validator of the SDK is often written out in the provider:
//
//	func name(v any, k string) (ws []string, errors []error) {
//		value := v.(string)
//		if !regexp.MustCompile("^[a-z]+$").MatchString(value) {
//			errors = append(errors, ...)
//		}
//		return
//	}
//
// checks follows its statements in order, and reads the conditions that lead to
// an error. It stops where the function can return without one, because what
// comes later does not apply to every value.
type checks struct {
	s     *reader
	in    scope
	depth int
	// argument is the first parameter, value what holds its text, and errors
	// the list that is returned.
	argument, value, errors string
	patterns                map[string]ast.Expr // Local variables with a pattern.
	matches                 map[string]ast.Expr // Local results of a match.
	parsed                  map[string][]Limit  // What a local error says about the value.
	network                 string              // The network of a parsed CIDR block.
	onlyError               bool                // The function returns nothing but an error.
	arn, part               string              // The result of parsing an ARN, and the field of it that a condition is about.
	parts                   map[string]string
	emptyPasses             bool
	request, response       string // Parameters of a validator of the framework.
	trimmed                 bool   // value lacks the surrounding white space.
	typeOK, duration        string // The results of a string assertion and of parsing a duration.
	out                     []Limit
}

func (s *reader) checks(in scope, t *ast.FuncType, body *ast.BlockStmt, depth int) []Limit {
	var names []string
	for _, p := range t.Params.List {
		for _, n := range p.Names {
			names = append(names, n.Name)
		}
	}
	if body == nil || len(names) != 2 || t.Results == nil || depth > 6 {
		return nil
	}
	c := checks{s: s, in: in, depth: depth, argument: names[0], patterns: map[string]ast.Expr{}, matches: map[string]ast.Expr{}, parsed: map[string][]Limit{}}
	if last := t.Results.List[len(t.Results.List)-1]; len(last.Names) == 1 {
		c.errors = last.Names[0].Name
	}
	for _, stmt := range body.List {
		if ret, ok := stmt.(*ast.ReturnStmt); ok && len(ret.Results) == 2 && c.errors == "" {
			c.errors = identName(ret.Results[1])
		}
	}
	for _, stmt := range body.List {
		if !c.statement(stmt) {
			break
		}
	}
	return c.out
}

// validatorLimits reads a validator of the framework that the provider defines,
// for func Name() validator.String { return name{} } with name.ValidateString.
func (s *reader) validatorLimits(f *goFunc, depth int, unread *bool) []Limit {
	if f == nil || f.decl.Body == nil || len(f.decl.Body.List) != 1 || depth > 6 {
		return nil
	}
	ret, ok := f.decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	e := ret.Results[0]
	if ref, ok := e.(*ast.UnaryExpr); ok && ref.Op == token.AND {
		e = ref.X
	}
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	p := s.packages[f.file.dir]
	d := p.methods[typeName(lit.Type)+".ValidateString"]
	if d == nil || d.Body == nil || len(d.Type.Params.List) != 3 || len(d.Type.Params.List[1].Names) != 1 || len(d.Type.Params.List[2].Names) != 1 {
		return nil
	}
	c := checks{s: s, in: scope{file: p.origin[d], unread: unread}, depth: depth, request: d.Type.Params.List[1].Names[0].Name, response: d.Type.Params.List[2].Names[0].Name, patterns: map[string]ast.Expr{}, matches: map[string]ast.Expr{}, parsed: map[string][]Limit{}}
	for _, stmt := range d.Body.List {
		if !c.statement(stmt) {
			break
		}
	}
	return c.out
}

// requestValue recognizes request.ConfigValue.NAME().
func (c *checks) requestValue(e ast.Expr, names ...string) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || c.request == "" || len(call.Args) != 0 {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !slices.Contains(names, method.Sel.Name) {
		return false
	}
	value, ok := method.X.(*ast.SelectorExpr)
	return ok && value.Sel.Name == "ConfigValue" && identName(value.X) == c.request
}

// isMissing recognizes request.ConfigValue.IsNull() || request.ConfigValue.IsUnknown().
func (c *checks) isMissing(e ast.Expr) bool {
	if x, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && x.Op == token.LOR {
		return c.isMissing(x.X) && c.isMissing(x.Y)
	}
	return c.requestValue(e, "IsNull", "IsUnknown")
}

// addsError recognizes response.Diagnostics.AddError(...) and its like.
func (c *checks) addsError(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || c.response == "" || call.Ellipsis != token.NoPos {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	list, ok := method.X.(*ast.SelectorExpr)
	if !ok || list.Sel.Name != "Diagnostics" || identName(list.X) != c.response {
		return false
	}
	switch method.Sel.Name {
	case "AddError", "AddAttributeError":
		return true
	case "Append":
		if len(call.Args) != 1 {
			return false
		}
		made, ok := call.Args[0].(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := made.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg := c.in.file.imports[identName(sel.X)]
		return strings.HasSuffix(pkg, "/validatordiag") && strings.HasPrefix(sel.Sel.Name, "Invalid") || strings.HasSuffix(pkg, "/diag") && (sel.Sel.Name == "NewErrorDiagnostic" || sel.Sel.Name == "NewAttributeErrorDiagnostic")
	}
	return false
}

func identName(e ast.Expr) string {
	if x, ok := ast.Unparen(e).(*ast.Ident); ok {
		return x.Name
	}
	return ""
}

// statement reports whether the next one runs for every value without an error.
func (c *checks) statement(stmt ast.Stmt) bool {
	switch x := stmt.(type) {
	case *ast.AssignStmt:
		return c.assign(x)
	case *ast.DeclStmt, *ast.EmptyStmt:
		return true
	case *ast.ExprStmt:
		c.in.markUnread()
		return true
	case *ast.IfStmt:
		return c.condition(x)
	case *ast.ReturnStmt:
		// return helper(v, k)
		if len(x.Results) == 1 {
			if call, ok := x.Results[0].(*ast.CallExpr); ok && len(call.Args) == 2 && identName(call.Args[0]) == c.argument {
				c.add(c.s.limits(c.in, call.Fun, c.depth+1))
			}
		}
		return false
	}
	c.in.markUnread()
	return false
}

func (c *checks) assign(x *ast.AssignStmt) bool {
	for i, left := range x.Lhs {
		name := identName(left)
		if name == "" || name == "_" {
			continue
		}
		if name == c.value && len(x.Rhs) == 1 && c.trims(x.Rhs[0]) {
			c.trimmed = true
			continue
		}
		if name == c.value || name == c.argument {
			c.in.markUnread()
			return false // Later conditions are about another text.
		}
		delete(c.patterns, name)
		delete(c.matches, name)
		delete(c.parsed, name)
		if _, known := c.in.params[name]; known {
			c.in.params = maps.Clone(c.in.params)
			delete(c.in.params, name)
		}
		if name == c.duration {
			c.duration = ""
		}
		if len(x.Lhs) == len(x.Rhs) {
			probe := c.in
			probe.unread = nil
			if c.pattern(x.Rhs[i]) != nil {
				c.patterns[name] = x.Rhs[i]
			} else if c.match(x.Rhs[i]) != nil {
				c.matches[name] = x.Rhs[i]
			} else if _, ok := c.s.text(c.in, x.Rhs[i]); ok || len(c.s.limits(probe, x.Rhs[i], c.depth+1)) > 0 { // A pattern, or a whole validator.
				c.in = c.in.with(name, x.Rhs[i])
			}
		}
	}
	if assertion, ok := x.Rhs[0].(*ast.TypeAssertExpr); ok && len(x.Rhs) == 1 && identName(assertion.X) == c.argument && identName(assertion.Type) == "string" {
		c.value = identName(x.Lhs[0])
		if len(x.Lhs) == 2 {
			c.typeOK = identName(x.Lhs[1])
		}
	}
	if len(x.Lhs) == 1 && len(x.Rhs) == 1 && c.requestValue(x.Rhs[0], "ValueString") {
		c.value = identName(x.Lhs[0])
	}
	if call, ok := x.Rhs[0].(*ast.CallExpr); ok && len(x.Lhs) == 2 && len(x.Rhs) == 1 && len(call.Args) == 2 && c.isValue(call.Args[1]) {
		// matched, err := regexp.MatchString("^a", value)
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "MatchString" && c.in.file.imports[identName(sel.X)] == "regexp" {
			c.matches[identName(x.Lhs[0])] = &ast.CallExpr{
				Fun:  &ast.SelectorExpr{X: &ast.CallExpr{Fun: &ast.SelectorExpr{X: sel.X, Sel: ast.NewIdent("MustCompile")}, Args: call.Args[:1]}, Sel: sel.Sel},
				Args: call.Args[1:],
			}
		}
	}
	if last := identName(x.Lhs[len(x.Lhs)-1]); len(x.Rhs) == 1 && last != "" {
		if limits, ok := c.parse(x.Rhs[0]); ok {
			c.parsed[last] = limits
			switch {
			case len(limits) != 1 || len(x.Lhs) < 2:
			case limits[0].Pattern == "duration" && c.in.unread != nil:
				c.duration = identName(x.Lhs[0])
			case limits[0].Pattern == "ARN":
				c.arn, c.parts = identName(x.Lhs[0]), map[string]string{}
			case limits[0].Pattern == "CIDR block" && len(x.Lhs) == 3:
				c.network = identName(x.Lhs[1])
			}
		}
	}
	return true
}

// parsers are functions of common libraries that fail for another format.
var parsers = map[string]string{
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/structure.NormalizeJsonString": "JSON",
	"net.ParseCIDR":      "CIDR block",
	"time.ParseDuration": "duration",
	"github.com/aws/aws-sdk-go-v2/aws/arn.Parse": "ARN",
	"github.com/aws/aws-sdk-go-v2/aws/arn.IsARN": "ARN",
}

// parse returns the format that a parser of a common library demands, for
// result, err := net.ParseCIDR(value).
func (c *checks) parse(e ast.Expr) ([]Limit, bool) {
	call, ok := e.(*ast.CallExpr)
	isArgument := func(e ast.Expr) bool { return c.isValue(e) || identName(e) == c.argument }
	if !ok || !slices.ContainsFunc(call.Args, isArgument) {
		return nil, false
	}
	fun, in := call.Fun, c.in
	if v, ok := c.s.variable(in, fun); ok { // A parameter, such as parser(value).
		fun, in = v.expr, v.in
	}
	if f := c.s.callee(in.file, &ast.CallExpr{Fun: fun}); f != nil {
		params := c.s.bind(f, call.Args, c.in)
		if pattern := c.s.idPattern(f, params); pattern != "" {
			return []Limit{{Kind: "regex", Pattern: pattern}}, true
		}
		if limits := c.errorLimits(f, params, slices.IndexFunc(call.Args, isArgument)); len(limits) > 0 {
			return limits, true
		}
	}
	if !isArgument(call.Args[len(call.Args)-1]) {
		return nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	format := parsers[c.in.file.imports[identName(sel.X)]+"."+sel.Sel.Name]
	return []Limit{{Kind: "format", Pattern: format}}, format != "" && len(call.Args) == 1
}

// errorLimits reads a function of the provider such as
// func ValidateCIDRBlock(cidr string) error, which returns an error for a wrong value.
func (c *checks) errorLimits(f *goFunc, params map[string]literalValue, at int) []Limit {
	if f.decl.Body == nil || c.depth > 6 || f.decl.Type.Results == nil || len(f.decl.Type.Results.List) != 1 || identName(f.decl.Type.Results.List[0].Type) != "error" {
		return nil
	}
	value := ""
	for _, field := range f.decl.Type.Params.List {
		for _, name := range field.Names {
			if at == 0 && identName(field.Type) == "string" {
				value = name.Name
			}
			at--
		}
	}
	if value == "" {
		return nil
	}
	delete(params, value)
	inner := checks{s: c.s, in: scope{file: f.file, params: params, unread: c.in.unread}, depth: c.depth + 1, value: value, onlyError: true, patterns: map[string]ast.Expr{}, matches: map[string]ast.Expr{}, parsed: map[string][]Limit{}}
	for _, stmt := range f.decl.Body.List {
		if !inner.statement(stmt) {
			break
		}
	}
	return inner.out
}

const cidrNetwork = "CIDR network"

// sameNetwork recognizes value == ipnet.String() and equal(value, ipnet.String()).
func (c *checks) sameNetwork(a, b ast.Expr) bool {
	call, ok := b.(*ast.CallExpr)
	if !ok || c.network == "" || len(call.Args) != 0 || !c.isValue(a) {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "String" && identName(sel.X) == c.network
}

// trims recognizes strings.TrimSpace(value).
func (c *checks) trims(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !c.isValue(call.Args[0]) {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "TrimSpace" && c.in.file.imports[identName(sel.X)] == "strings"
}

func (c *checks) condition(x *ast.IfStmt) bool {
	if init, ok := x.Init.(*ast.AssignStmt); ok && !c.assign(init) {
		return false
	}
	switch {
	case c.fails(x.Body.List):
		if !c.partOfARN(x.Cond) {
			limits := c.rejects(x.Cond)
			if len(limits) == 0 {
				if not, ok := x.Cond.(*ast.UnaryExpr); !ok || not.Op != token.NOT || c.typeOK == "" || identName(not.X) != c.typeOK {
					c.in.markUnread()
				}
			}
			c.add(limits)
		}
	case !returns(x.Body):
		if c.in.unread != nil && len(x.Body.List) > 0 {
			c.in.markUnread()
		}
		if c.changes(x.Body) {
			c.in.markUnread()
			return false
		}
		if x.Else != nil {
			return c.otherwise(x)
		}
	case c.isMissing(x.Cond), c.nilArgument(x.Cond):
	case c.hasErrors(x.Cond): // It only returns what was found before.
	case c.isEmpty(x.Cond):
		c.emptyPasses = true
	default:
		c.in.markUnread()
		return false
	}
	// The other branch runs only for values that did not fail here.
	switch other := x.Else.(type) {
	case nil:
	case *ast.IfStmt:
		return c.condition(other)
	case *ast.BlockStmt:
		for _, stmt := range other.List {
			if _, ok := stmt.(*ast.ReturnStmt); ok {
				c.in.markUnread()
				return false
			}
			if !c.statement(stmt) {
				return false
			}
		}
	}
	return true
}

// otherwise reads the other branch of a condition whose first branch accepts the
// value. It applies to the remaining values only, and is read if these are all
// but the empty text.
func (c *checks) otherwise(x *ast.IfStmt) bool {
	if !c.isEmpty(x.Cond) {
		c.in.markUnread()
		return !returns(x.Else) && !c.changes(x.Else)
	}
	before := c.emptyPasses
	c.emptyPasses = true
	defer func() { c.emptyPasses = before }()
	if other, ok := x.Else.(*ast.IfStmt); ok {
		return c.condition(other)
	}
	for _, stmt := range x.Else.(*ast.BlockStmt).List {
		if !c.statement(stmt) {
			return false
		}
	}
	return true
}

// changes reports whether a statement assigns to a variable from outside of it,
// other than to collect messages.
func (c *checks) changes(stmt ast.Stmt) (found bool) {
	ast.Inspect(stmt, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok && a.Tok != token.DEFINE && !(len(a.Rhs) == 1 && isAppend(a.Rhs[0])) {
			found = true
		}
		return !found
	})
	return found
}

// fails reports whether a block always reports an error.
func (c *checks) fails(body []ast.Stmt) bool {
	for _, stmt := range body {
		switch x := stmt.(type) {
		case *ast.SwitchStmt: // Each case, and there is a default.
			complete := false
			for _, clause := range x.Body.List {
				clause := clause.(*ast.CaseClause)
				if !c.fails(clause.Body) {
					return false
				}
				complete = complete || clause.List == nil
			}
			if complete {
				return true
			}
			return false
		case *ast.IfStmt:
			if other, ok := x.Else.(*ast.BlockStmt); ok && c.fails(x.Body.List) && c.fails(other.List) {
				return true
			}
			if returns(x) {
				return false
			}
		case *ast.AssignStmt:
			if len(x.Lhs) == 1 && len(x.Rhs) == 1 && c.errors != "" && identName(x.Lhs[0]) == c.errors && isAppend(x.Rhs[0]) {
				return true
			}
		case *ast.ReturnStmt:
			if c.onlyError {
				return len(x.Results) == 1 && identName(x.Results[0]) != "nil"
			}
			if len(x.Results) != 2 {
				return false
			}
			if list, ok := x.Results[1].(*ast.CompositeLit); ok {
				return len(list.Elts) > 0
			}
			return isAppend(x.Results[1])
		case *ast.ExprStmt:
			if c.addsError(x.X) {
				return true
			}
		case *ast.DeclStmt:
		default:
			return false
		}
	}
	return false
}

// returns reports whether a statement can leave the function.
func returns(stmt ast.Stmt) (found bool) {
	ast.Inspect(stmt, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		_, ok := n.(*ast.ReturnStmt)
		found = found || ok
		return true
	})
	return found
}

func isAppend(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	// append(errors, more...) can add nothing.
	return ok && identName(call.Fun) == "append" && len(call.Args) > 1 && call.Ellipsis == token.NoPos
}

func (c *checks) add(limits []Limit) {
	for _, l := range limits {
		if c.trimmed && (l.Kind != "length_range" || l.Max != math.MaxInt64) && l.Pattern != "JSON" {
			continue // White space makes a difference.
		}
		if c.emptyPasses {
			switch l.Kind {
			case "regex":
				l.Pattern = "^$|(?:" + l.Pattern + ")"
			case "length_range":
				if l.Min = 0; l.Max == math.MaxInt64 {
					continue
				}
			case "not_regex":
				if re, err := regexp.Compile(l.Pattern); err != nil || re.MatchString("") {
					continue
				}
			case "format":
				l.Optional = true
			case "enum":
				l.Values = append([]string{""}, l.Values...)
			default:
				continue
			}
		}
		if l.Pattern == "duration" && (l.Min != 0 || l.Max != 0) {
			if i := slices.IndexFunc(c.out, func(other Limit) bool { return other.Pattern == l.Pattern && other.Optional == l.Optional }); i >= 0 {
				previous := c.out[i]
				if previous.Min != 0 || previous.Max != 0 {
					l.Min, l.Max = max(previous.Min, l.Min), min(previous.Max, l.Max)
				}
				c.out[i] = l
				continue
			}
		}
		if l.Pattern == cidrNetwork { // It says more than that the value is a CIDR block.
			c.out = slices.DeleteFunc(c.out, func(x Limit) bool { return x.Pattern == "CIDR block" })
		}
		c.out = append(c.out, l)
	}
}

// rejects returns the limits of a value for which a condition is false.
func (c *checks) rejects(e ast.Expr) []Limit {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident, *ast.CallExpr:
		return c.matched(x, true)
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			return c.matched(x.X, false)
		}
	case *ast.BinaryExpr:
		if x.Op == token.LOR {
			a, b := c.rejects(x.X), c.rejects(x.Y)
			if len(a) == 0 || len(b) == 0 {
				c.in.markUnread()
			}
			return append(a, b...)
		}
		if c.isEmpty(x) {
			return []Limit{{Kind: "length_range", Min: 1, Max: math.MaxInt64}}
		}
		if limits, ok := c.parsed[identName(x.X)]; ok && x.Op == token.NEQ && identName(x.Y) == "nil" {
			return limits
		}
		if x.Op == token.NEQ && c.sameNetwork(x.X, x.Y) {
			return []Limit{{Kind: "format", Pattern: cidrNetwork}}
		}
		if c.duration != "" {
			if l, ok := c.durationBound(x); ok {
				return []Limit{l}
			}
		}
		call, ok := x.X.(*ast.CallExpr)
		if !ok || identName(call.Fun) != "len" || len(call.Args) != 1 || !c.isValue(call.Args[0]) {
			return nil
		}
		n, ok := c.s.integer(c.in, x.Y)
		if !ok || n < 1 {
			return nil
		}
		switch x.Op {
		case token.GTR:
			return []Limit{{Kind: "length_range", Max: n}}
		case token.GEQ:
			return []Limit{{Kind: "length_range", Max: n - 1}}
		case token.LSS:
			return []Limit{{Kind: "length_range", Min: n, Max: math.MaxInt64}}
		case token.LEQ:
			return []Limit{{Kind: "length_range", Min: n + 1, Max: math.MaxInt64}}
		}
	}
	return nil
}

// durationBound reads a comparison of a parsed duration with a constant.
func (c *checks) durationBound(x *ast.BinaryExpr) (Limit, bool) {
	unit := time.Nanosecond
	if call, ok := x.X.(*ast.CallExpr); ok && len(call.Args) == 0 {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || identName(sel.X) != c.duration {
			return Limit{}, false
		}
		unit = map[string]time.Duration{"Seconds": time.Second, "Minutes": time.Minute, "Hours": time.Hour}[sel.Sel.Name]
	} else if identName(x.X) != c.duration {
		return Limit{}, false
	}
	n, ok := c.s.integer(c.in, x.Y)
	// At these magnitudes the float64 methods distinguish adjacent nanoseconds.
	if !ok || unit == 0 || n < -int64(24*time.Hour/unit) || n > int64(24*time.Hour/unit) {
		return Limit{}, false
	}
	n *= int64(unit)
	l := Limit{Kind: "format", Pattern: "duration", Min: math.MinInt64, Max: math.MaxInt64}
	switch x.Op {
	case token.LSS:
		l.Min = n
	case token.LEQ:
		l.Min = n + 1
	case token.GTR:
		l.Max = n
	case token.GEQ:
		l.Max = n - 1
	default:
		return Limit{}, false
	}
	return l, true
}

func (c *checks) nilArgument(e ast.Expr) bool {
	x, ok := ast.Unparen(e).(*ast.BinaryExpr)
	return c.in.unread != nil && ok && x.Op == token.EQL && c.argument != "" && identName(x.X) == c.argument && identName(x.Y) == "nil"
}

// matched returns the limit of a value that must match, or must not if a match
// is what leads to an error.
func (c *checks) matched(e ast.Expr, rejects bool) []Limit {
	if local := c.matches[identName(e)]; local != nil {
		e = local
	}
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok && len(call.Args) == 2 {
		if !rejects && c.sameNetwork(call.Args[0], call.Args[1]) {
			return []Limit{{Kind: "format", Pattern: cidrNetwork}}
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && c.in.file.imports[identName(sel.X)] == "strings" && c.isValue(call.Args[0]) {
			if text, ok := c.s.text(c.in, call.Args[1]); ok {
				text = regexp.QuoteMeta(text)
				switch sel.Sel.Name {
				case "HasPrefix":
					text = "^" + text
				case "HasSuffix":
					text += "$"
				case "Contains":
				default:
					return nil
				}
				return c.s.pattern(c.in, &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(text)}, rejects)
			}
		}
	}
	if pattern := c.match(e); pattern != nil {
		return c.s.pattern(c.in, pattern, rejects)
	}
	return nil
}

// hasErrors recognizes len(errors) > 0.
func (c *checks) hasErrors(e ast.Expr) bool {
	x, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok || x.Op != token.GTR && x.Op != token.NEQ {
		return false
	}
	call, ok := x.X.(*ast.CallExpr)
	zero, isNumber := x.Y.(*ast.BasicLit)
	return ok && isNumber && zero.Value == "0" && identName(call.Fun) == "len" && len(call.Args) == 1 && c.errors != "" && identName(call.Args[0]) == c.errors
}

func (c *checks) isEmpty(e ast.Expr) bool {
	x, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok || x.Op != token.EQL {
		return false
	}
	lit, ok := x.Y.(*ast.BasicLit)
	if !ok {
		return false
	}
	if call, ok := x.X.(*ast.CallExpr); ok {
		return identName(call.Fun) == "len" && len(call.Args) == 1 && c.isValue(call.Args[0]) && lit.Value == "0"
	}
	text, err := strconv.Unquote(lit.Value)
	return err == nil && lit.Kind == token.STRING && text == "" && c.isValue(x.X)
}

// partOfARN reads a condition about one field of a parsed ARN, which leads to
// an error, such as parsed.AccountID != "" && !accounts.MatchString(parsed.AccountID).
func (c *checks) partOfARN(e ast.Expr) bool {
	if c.arn == "" {
		return false
	}
	ast.Inspect(e, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && identName(sel.X) == c.arn {
			c.part = sel.Sel.Name
		}
		return c.part == ""
	})
	defer func() { c.part = "" }()
	if c.part == "" {
		return false
	}
	before := c.parts[c.part]
	optional := ""
	if x, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && x.Op == token.LAND {
		first, ok := x.X.(*ast.BinaryExpr)
		if !ok || first.Op != token.NEQ || !c.isEmpty(&ast.BinaryExpr{X: first.X, Op: token.EQL, Y: first.Y}) {
			return true
		}
		e, optional = x.Y, "?"
	}
	limits := c.rejects(e)
	if len(limits) == 0 {
		c.in.markUnread()
	}
	for _, l := range limits {
		if text, ok := strings.CutPrefix(l.Pattern, "^"); l.Kind == "regex" && ok && strings.HasSuffix(text, "$") {
			c.parts[c.part] = "(?:" + strings.TrimSuffix(text, "$") + ")" + optional
		} else if l.Kind == "length_range" && l.Min == 1 && before == "" {
			c.parts[c.part] = ".+"
		}
	}
	pattern := "^arn"
	var patternSb614 strings.Builder
	for _, name := range []string{"Partition", "Service", "Region", "AccountID"} {
		part := c.parts[name]
		if part == "" {
			part = "[^:]*"
		} else if part == ".+" {
			part = "[^:]+"
		}
		patternSb614.WriteString(":" + part)
	}
	pattern += patternSb614.String()
	if pattern += ":"; c.parts["Resource"] == ".+" {
		pattern += "(?s:.+)"
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return true
	}
	for i := range c.out {
		if c.out[i].Pattern == "ARN" {
			c.out[i].Values = []string{pattern}
		}
	}
	return true
}

// isValue accepts value and v.(string).
func (c *checks) isValue(e ast.Expr) bool {
	if c.part != "" {
		sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
		return ok && identName(sel.X) == c.arn && sel.Sel.Name == c.part
	}
	if x, ok := ast.Unparen(e).(*ast.TypeAssertExpr); ok {
		return identName(x.X) == c.argument && identName(x.Type) == "string"
	}
	return c.value != "" && identName(e) == c.value || c.requestValue(e, "ValueString")
}

// match returns the pattern of P.MatchString(value) and P.Match([]byte(value)).
func (c *checks) match(e ast.Expr) ast.Expr {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	// A function of the provider that returns P.MatchString(text).
	if f := c.s.callee(c.in.file, call); f != nil && f.decl.Body != nil && len(f.decl.Body.List) == 1 && len(f.decl.Type.Params.List) == 1 && len(f.decl.Type.Params.List[0].Names) == 1 && c.isValue(call.Args[0]) && c.depth < 6 {
		if ret, ok := f.decl.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			inner := checks{s: c.s, in: scope{file: f.file}, depth: c.depth + 1, value: f.decl.Type.Params.List[0].Names[0].Name}
			if pattern := inner.match(ret.Results[0]); pattern != nil {
				if text, ok := c.s.text(inner.in, pattern); ok {
					return &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(text)}
				}
			}
		}
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	text := call.Args[0]
	if sel.Sel.Name == "Match" {
		bytes, ok := text.(*ast.CallExpr)
		if !ok || len(bytes.Args) != 1 {
			return nil
		}
		if _, ok := bytes.Fun.(*ast.ArrayType); !ok {
			return nil
		}
		text = bytes.Args[0]
	} else if sel.Sel.Name != "MatchString" {
		return nil
	}
	if !c.isValue(text) {
		return nil
	}
	return c.pattern(sel.X)
}

// pattern returns the text in regexp.MustCompile(text), also behind a variable.
func (c *checks) pattern(e ast.Expr) ast.Expr {
	if local := c.patterns[identName(e)]; local != nil {
		e = local
	} else if v, ok := c.s.variable(c.in, e); ok && v.in.file == c.in.file {
		e = v.expr
	}
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "MustCompile" {
		return call.Args[0]
	}
	// A function of the provider that compiles its argument, such as a cache.
	if f := c.s.callee(c.in.file, call); f != nil && f.decl.Type.Results != nil && len(f.decl.Type.Results.List) == 1 && len(f.decl.Type.Params.List) == 1 {
		if star, ok := f.decl.Type.Results.List[0].Type.(*ast.StarExpr); ok && identName(f.decl.Type.Params.List[0].Type) == "string" {
			if sel, ok := star.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Regexp" && f.file.imports[identName(sel.X)] == "regexp" {
				return call.Args[0]
			}
		}
	}
	return nil
}
