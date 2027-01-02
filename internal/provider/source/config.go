package source

import (
	"go/ast"
	"go/token"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// Configuration is the schema key for a provider's own configuration.
const Configuration = "@provider"

const (
	sdkSchema       = "github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	frameworkConfig = frameworkPackages + "/provider"
)

func fromPackage(f *goFile, e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == name && f.imports[identName(sel.X)] == pkg
}

func keyed(lit *ast.CompositeLit, name string) ast.Expr {
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok && keyName(kv.Key) == name {
			return kv.Value
		}
	}
	return nil
}

// configExpression resolves maps returned directly by a helper or stored in
// a variable. It does not follow maps handed to code that could mutate them.
func (s *reader) configExpression(sc scope, e ast.Expr, depth int) literalValue {
	if depth < 8 {
		if call, ok := e.(*ast.CallExpr); ok {
			if f := s.callee(sc.file, call); f != nil && f.decl.Body != nil && len(f.decl.Body.List) == 1 {
				if ret, ok := f.decl.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
					return s.configExpression(scope{file: f.file, params: s.bind(f, call.Args, sc)}, ret.Results[0], depth+1)
				}
			}
		}
		if name := identName(e); name != "" {
			if value, ok := sc.params[name]; ok {
				return s.configExpression(value.in, value.expr, depth+1)
			}
			var value ast.Expr
			var assignments int
			var local ast.Node
			for _, decl := range sc.file.syntax.Decls {
				if f, ok := decl.(*ast.FuncDecl); ok && e.Pos() >= f.Pos() && e.End() <= f.End() {
					local = f
					break
				}
			}
			if !sc.file.locals[name] {
				local = nil
			}
			var nodes []ast.Node
			if local != nil {
				nodes = []ast.Node{local}
			} else if !ast.IsExported(name) {
				for _, file := range s.packages[sc.file.dir].files {
					nodes = append(nodes, file.syntax)
				}
			}
			uses := map[ast.Expr]bool{e: true}
			for _, node := range nodes {
				ast.Inspect(node, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.AssignStmt:
						if local != nil && x.Tok == token.DEFINE && len(x.Lhs) == 1 && len(x.Rhs) == 1 && identName(x.Lhs[0]) == name {
							value, uses[x.Lhs[0]] = x.Rhs[0], true
							assignments++
						}
					case *ast.KeyValueExpr:
						if key := keyName(x.Key); key == "Schema" || key == "Blocks" || key == "Attributes" {
							uses[x.Value] = true
						}
					case *ast.ReturnStmt:
						for _, result := range x.Results {
							uses[result] = true
						}
					case *ast.ValueSpec:
						if local == nil && len(x.Names) == 1 && len(x.Values) == 1 && x.Names[0].Name == name {
							value, uses[x.Names[0]] = x.Values[0], true
							assignments++
						}
					}
					return true
				})
			}
			if assignments == 1 && value != nil {
				for _, node := range nodes {
					ast.Inspect(node, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && id.Name == name && !uses[id] {
							value = nil
						}
						return value != nil
					})
				}
				if value != nil {
					if local == nil {
						if v, ok := s.variable(sc, e); ok {
							return s.configExpression(v.in, value, depth+1)
						}
					} else {
						return s.configExpression(sc, value, depth+1)
					}
				}
			}
		}
	}
	return literalValue{e, sc}
}

func (s *reader) configMap(sc scope, e ast.Expr) map[string]argument {
	v := s.configExpression(sc, e, 0)
	lit, ok := v.expr.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	if _, ok := lit.Type.(*ast.MapType); !ok {
		return nil
	}
	fields := map[string]argument{}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		name := s.name(v.in.file, kv.Key)
		if name == "" {
			return nil
		}
		got := s.field(v.in, kv.Value, 0, false, true)
		if got.fact == noField {
			got.unread = true
		}
		if got.fact != outputField {
			fields[name] = got
		}
	}
	return fields
}

func frameworkMethod(f *goFile, d *ast.FuncDecl, name string) bool {
	if d == nil || d.Body == nil || d.Type.Results != nil || len(d.Type.Params.List) != 3 {
		return false
	}
	params := d.Type.Params.List
	response, ok := params[2].Type.(*ast.StarExpr)
	return ok && fromPackage(f, params[0].Type, "context", "Context") &&
		fromPackage(f, params[1].Type, frameworkConfig, name+"Request") &&
		fromPackage(f, response.X, frameworkConfig, name+"Response")
}

func (s *reader) frameworkConfig(f *goFile, d *ast.FuncDecl) map[string]argument {
	if !frameworkMethod(f, d, "Schema") || len(d.Type.Params.List[2].Names) != 1 {
		return nil
	}
	// Only the schema assigned to the response is the provider's schema.
	response := d.Type.Params.List[2].Names[0].Name
	if len(d.Body.List) == 0 {
		return nil
	}
	for _, stmt := range d.Body.List[:len(d.Body.List)-1] {
		a, ok := stmt.(*ast.AssignStmt)
		if !ok || a.Tok != token.DEFINE || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
			return nil
		}
		if _, ok := a.Rhs[0].(*ast.CompositeLit); !ok {
			return nil
		}
	}
	a, ok := d.Body.List[len(d.Body.List)-1].(*ast.AssignStmt)
	if !ok || a.Tok != token.ASSIGN || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		return nil
	}
	sel, ok := a.Lhs[0].(*ast.SelectorExpr)
	if !ok || identName(sel.X) != response || sel.Sel.Name != "Schema" {
		return nil
	}
	v := s.configExpression(scope{file: f}, a.Rhs[0], 0)
	lit, ok := v.expr.(*ast.CompositeLit)
	if !ok || !fromPackage(v.in.file, lit.Type, frameworkConfig+"/schema", "Schema") {
		return nil
	}
	fields := map[string]argument{}
	for _, name := range []string{"Attributes", "Blocks"} {
		if part := keyed(lit, name); part != nil {
			got := s.configMap(v.in, part)
			if got == nil {
				return nil
			}
			maps.Copy(fields, got)
		}
	}
	return fields
}

func (s *reader) configuration(files []*goFile, names []string) Facts {
	var sdk, framework []map[string]argument
	for _, f := range files {
		if strings.HasPrefix(f.name, "vendor/") {
			continue
		}
		p := s.packages[f.dir]
		if slices.Contains(slices.Collect(maps.Values(f.imports)), sdkSchema) {
			for _, d := range f.syntax.Decls {
				var schemas []map[string]argument
				changed := false
				ast.Inspect(d, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.CompositeLit:
						if fromPackage(f, x.Type, sdkSchema, "Provider") {
							fields := map[string]argument{}
							if e := keyed(x, "Schema"); e != nil {
								fields = s.configMap(scope{file: f}, e)
							}
							schemas = append(schemas, fields)
							return false
						}
					case *ast.AssignStmt:
						for _, lhs := range x.Lhs {
							ast.Inspect(lhs, func(n ast.Node) bool {
								if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Schema" {
									changed = true
								}
								return !changed
							})
						}
					}
					return true
				})
				if changed && len(schemas) > 0 {
					return Facts{}
				}
				sdk = append(sdk, schemas...)
			}
		}
		for _, decl := range f.syntax.Decls {
			d, ok := decl.(*ast.FuncDecl)
			if !ok || d.Recv == nil || len(d.Recv.List) != 1 || d.Name.Name != "Schema" {
				continue
			}
			receiver := typeName(d.Recv.List[0].Type)
			configure := p.methods[receiver+".Configure"]
			if configure == nil || !frameworkMethod(p.origin[configure], configure, "Configure") {
				continue
			}
			fields := s.frameworkConfig(f, d)
			if fields != nil {
				if method := p.methods[receiver+".ConfigValidators"]; method != nil {
					s.configMethodValidators(fields, p.origin[method], method)
				}
				if p.methods[receiver+".ValidateConfig"] != nil {
					fields[""] = argument{unread: true}
				}
			}
			framework = append(framework, fields)
		}
	}
	// Alternative implementations of the same SDK are not a mux we can identify.
	if len(sdk) > 1 || len(framework) > 1 {
		return Facts{}
	}
	out := Facts{Config: len(sdk)+len(framework) > 0}
	if !out.Config {
		return out
	}
	var variants []Facts
	names = slices.Sorted(slices.Values(names))
	for _, fields := range append(sdk, framework...) {
		one := Facts{}
		if fields[""].unread {
			one.Unread = append(one.Unread, "")
			delete(fields, "")
		}
		if fields == nil || len(fields) != len(names) {
			return Facts{}
		}
		for _, name := range names {
			field, ok := fields[name]
			if !ok {
				return Facts{}
			}
			one.configLimits(name, field, "", fields)
			for _, path := range slices.Sorted(maps.Keys(field.nested)) {
				parent := path[:strings.LastIndexByte(path, '.')+1]
				one.configLimits(name+"."+path, field.nested[path], field.sdkPrefix(name, strings.TrimSuffix(parent, ".")), field.nested)
			}
		}
		variants = append(variants, one)
	}
	if len(variants) == 2 {
		for _, name := range names {
			a, b := sdk[0][name], framework[0][name]
			if !sameConfigShape(a, b) || len(a.nested) != len(b.nested) {
				return Facts{}
			}
			for path, arg := range a.nested {
				if other, ok := b.nested[path]; !ok || !sameConfigShape(arg, other) {
					return Facts{}
				}
			}
		}
	}
	out.Limits = map[string][]Limit{}
	for _, one := range variants {
		out.Unread = append(out.Unread, one.Unread...)
		out.Integers = append(out.Integers, one.Integers...)
		for path, limits := range one.Limits {
			prior := out.Limits[path]
			for _, l := range limits {
				if l.Kind == "conflicts_with" || l.Kind == "required_with" {
					if i := slices.IndexFunc(prior, func(r Limit) bool { return sameLimitKind(l, r) }); i >= 0 {
						peers := append(slices.Clone(prior[i].Fields), l.Fields...)
						slices.Sort(peers)
						out.Limits[path][i].Fields = slices.Compact(peers)
						continue
					}
				}
				if slices.ContainsFunc(prior, func(r Limit) bool { return reflect.DeepEqual(l, r) }) {
					continue
				}
				if slices.ContainsFunc(prior, func(r Limit) bool { return sameLimitKind(l, r) }) {
					out.Unread = append(out.Unread, path)
					continue
				}
				out.Limits[path] = append(out.Limits[path], l)
			}
			for _, l := range prior {
				if l.Kind != "conflicts_with" && l.Kind != "required_with" && slices.ContainsFunc(limits, func(r Limit) bool { return sameLimitKind(l, r) }) &&
					!slices.ContainsFunc(limits, func(r Limit) bool { return reflect.DeepEqual(l, r) }) {
					out.Unread = append(out.Unread, path)
					out.Limits[path] = slices.DeleteFunc(out.Limits[path], func(r Limit) bool { return reflect.DeepEqual(l, r) })
				}
			}
		}
	}
	slices.Sort(out.Unread)
	slices.Sort(out.Integers)
	out.Unread, out.Integers = slices.Compact(out.Unread), slices.Compact(out.Integers)
	return out
}

func configShape(kind string) string {
	switch kind {
	case "Bool", "String", "List", "Set", "Map", "Single":
		return kind
	case "Int", "Float", "Int32", "Int64", "Float32", "Float64", "Number":
		return "Number"
	}
	return ""
}

func sameConfigShape(a, b argument) bool {
	return a.shape == "" || b.shape == "" || a.shape == b.shape
}

func sameLimitKind(a, b Limit) bool {
	return a.Kind == b.Kind && a.Each == b.Each && a.Object == b.Object && (a.Kind != "format" || a.Pattern == b.Pattern)
}

func (f *Facts) configLimits(path string, field argument, sdkPrefix string, fields map[string]argument) {
	_, nested, _ := strings.Cut(path, ".")
	parent := nested[:strings.LastIndexByte(nested, '.')+1]
	member := func(peer string) bool { _, ok := fields[parent+peer]; return ok }
	for _, group := range field.groups {
		prefix := ""
		if group.sdk {
			prefix = sdkPrefix
		}
		if prefix == noSDKPrefix || len(groupPeers(group.names, false, prefix, member)) == 0 {
			field.unread = true
		}
	}
	f.addLimits(path, field, sdkPrefix, member)
	for i, l := range f.Limits[path] {
		if l.Kind == "enum" {
			f.Limits[path][i].Values = slices.Sorted(slices.Values(l.Values))
		}
	}
	if field.integer {
		f.Integers = append(f.Integers, path)
	}
	if field.unread {
		f.Unread = append(f.Unread, path)
	}
}

func (s *reader) configMethodValidators(fields map[string]argument, f *goFile, method *ast.FuncDecl) {
	if returnsListOf(f, method, frameworkConfig) && method.Body != nil && len(method.Body.List) == 1 {
		if ret, ok := method.Body.List[0].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			if identName(ret.Results[0]) == "nil" {
				return
			}
			if list, ok := ret.Results[0].(*ast.CompositeLit); ok {
				for _, e := range list.Elts {
					kind, names := s.frameworkGroup(f, e, false, false)
					if len(names) < 2 || slices.ContainsFunc(names, func(name string) bool { _, ok := fields[name]; return !ok }) {
						fields[""] = argument{unread: true}
						continue
					}
					for i, name := range names {
						if i == 0 || kind == "ConflictsWith" {
							field := fields[name]
							field.groups = append(field.groups, argumentGroup{kind: kind, names: names})
							fields[name] = field
						}
					}
				}
				return
			}
		}
	}
	fields[""] = argument{unread: true}
}
