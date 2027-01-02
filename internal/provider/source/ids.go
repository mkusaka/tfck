package source

import (
	"go/ast"
	"go/token"
	"regexp"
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
func (s *reader) idPattern(f *goFunc) string {
	if f == nil || f.decl.Body == nil || len(f.decl.Type.Params.List) != 1 {
		return ""
	}
	var typ string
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
			if ref, ok := call.Args[0].(*ast.UnaryExpr); ok && ref.Op == token.AND {
				if lit, ok := ref.X.(*ast.CompositeLit); ok {
					typ = identName(lit.Type)
				}
			}
		}
		if sel.Sel.Name == "Parse" && len(call.Args) == 2 {
			fold = identName(call.Args[1]) != "false"
		}
		return true
	})
	p := s.packages[f.file.dir]
	d := p.methods[typ+".Segments"]
	if typ == "" || d == nil || d.Body == nil || len(d.Body.List) != 1 {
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
