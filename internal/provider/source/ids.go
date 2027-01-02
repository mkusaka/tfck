package source

import (
	"go/ast"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

// idPackage has the parser for IDs that are paths of segments. Each kind of ID
// is a type that declares its segments:
//
//	func (id SubnetId) Segments() []resourceids.Segment {
//		return []resourceids.Segment{
//			resourceids.StaticSegment("subscriptions", "subscriptions", "subscriptions"),
//			resourceids.SubscriptionIdSegment("subscriptionId", "1234"),
//			...
const idPackage = "github.com/hashicorp/go-azure-helpers/resourcemanager/resourceids"

// idPattern returns the pattern of the IDs that a function parses: one that
// calls NewParserFromResourceIdType(&T{}), and Parse(text, ignoreCase) on that.
// The type can be an argument as well.
func (s *reader) idPattern(f *goFunc, params map[string]literalValue) string {
	if f == nil || f.decl.Body == nil {
		return ""
	}
	var typ string
	p := s.packages[f.file.dir]
	fold := true
	ast.Inspect(f.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if sel.Sel.Name == "NewParserFromResourceIdType" && len(call.Args) == 1 && f.file.imports[identName(sel.X)] == idPackage {
			in, arg := scope{file: f.file, params: params}, call.Args[0]
			for range 6 {
				v, ok := s.variable(in, arg)
				if !ok {
					break
				}
				in, arg = v.in, v.expr
			}
			if ref, ok := arg.(*ast.UnaryExpr); ok && ref.Op == token.AND {
				if lit, ok := ref.X.(*ast.CompositeLit); ok {
					p, typ = s.packages[in.file.dir], identName(lit.Type)
					if sel, ok := lit.Type.(*ast.SelectorExpr); ok {
						p, typ = s.imported(in.file, identName(sel.X)), sel.Sel.Name
					}
				}
			}
		}
		if sel.Sel.Name == "Parse" && len(call.Args) == 2 {
			fold = identName(call.Args[1]) != "false"
		}
		return true
	})
	if p == nil || typ == "" {
		return ""
	}
	d := p.methods[typ+".Segments"]
	if d == nil || d.Body == nil || len(d.Body.List) != 1 {
		return ""
	}
	ret, ok := d.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return ""
	}
	list, ok := ret.Results[0].(*ast.CompositeLit)
	if !ok || len(list.Elts) < 2 {
		return ""
	}
	in := scope{file: p.origin[d]}
	var out strings.Builder
	out.WriteString("^")
	if fold {
		out.WriteString("(?i)")
	}
	for i, e := range list.Elts {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return ""
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || in.file.imports[identName(sel.X)] != idPackage {
			return ""
		}
		part := "[^/]+"
		switch sel.Sel.Name {
		case "StaticSegment", "ResourceProviderSegment":
			if len(call.Args) != 3 {
				return ""
			}
			text, ok := s.text(in, call.Args[1])
			if !ok {
				return ""
			}
			part = regexp.QuoteMeta(text)
		case "ConstantSegment", "UserSpecifiedSegment", "ResourceGroupSegment", "SubscriptionIdSegment":
		case "ScopeSegment": // Any path, in front or at the end.
			if i != 0 && i != len(list.Elts)-1 {
				return ""
			}
			part = ".+"
		default:
			return ""
		}
		if i == 0 && part != ".+" {
			out.WriteString("/?")
		} else if i > 0 {
			out.WriteString("/")
		}
		out.WriteString(part)
	}
	return out.String() + "/?$"
}

// resourceID returns the pattern of the ID that a resource parses back from the
// state, as in ParseThingID(d.Id()). Its code has to be in a directory of its
// own, and to parse the same kind everywhere.
func (s *reader) resourceID(typ string) (out string) {
	_, short, _ := strings.Cut(typ, "_")
	found := false
	for dir, p := range s.packages {
		if path.Base(dir) != short || strings.HasPrefix(dir, "vendor/") {
			continue
		}
		if found {
			return ""
		}
		found = true
		files := map[*ast.FuncDecl]*goFile{}
		maps.Copy(files, p.origin)
		for _, f := range p.funcs {
			files[f.decl] = f.file
		}
		kinds := map[string]bool{}
		for d, f := range files {
			if strings.Contains(path.Base(f.name), "data_source") || d.Body == nil {
				continue
			}
			ast.Inspect(d.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					return true
				}
				of, ok := call.Args[0].(*ast.CallExpr)
				if !ok || len(of.Args) != 0 {
					return true
				}
				if sel, ok := of.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Id" {
					kinds[strings.Replace(s.idPattern(s.callee(f, call), nil), "(?i)", "", 1)] = true
				}
				return true
			})
		}
		if len(kinds) == 1 {
			out = slices.Collect(maps.Keys(kinds))[0]
		}
	}
	return out
}
