// Package fix locates Terraform source edits and verifies command-line repairs.
package fix

import (
	"context"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

type Span struct{ Start, End int }

type NameRequest struct {
	Span
	Code, Suggestion string
	RequestedName    string
}

type change struct {
	Span
	text string
}

type target struct {
	Span
	bare, root bool // bare keys and traversal roots have reserved words
}

func bounds(r hcl.Range) Span { return Span{r.Start.Byte, r.End.Byte} }

type syntax struct {
	text string
	body *hclsyntax.Body
}

func parse(name, text string) syntax {
	f, ds := hclsyntax.ParseConfig([]byte(text), name, hcl.InitialPos)
	if ds.HasErrors() {
		return syntax{text: text}
	}
	return syntax{text, f.Body.(*hclsyntax.Body)}
}

// NameTargets returns the exact token for each request (an empty span means no edit).
func NameTargets(ctx context.Context, name, text string, requests []NameRequest) []Span {
	found := parse(name, text).names(ctx, requests)
	result := make([]Span, len(found))
	for i, c := range found {
		result[i] = c.Span
	}
	return result
}

func (src syntax) names(ctx context.Context, requests []NameRequest) []change {
	found := make([]change, len(requests))
	if src.body == nil || len(requests) == 0 {
		return found
	}
	byRange := map[Span][]int{}
	providerSite := map[Span][]int{}
	for i, r := range requests {
		if r.Code == "TFCK-V001" && r.RequestedName != "" {
			providerSite[r.Span] = append(providerSite[r.Span], i)
			continue
		}
		byRange[r.Span] = append(byRange[r.Span], i)
	}
	mark := func(i int, t target, name string) {
		if !hclsyntax.ValidIdentifier(name) || src.text[t.Start:t.End] == name ||
			t.bare && name == "for" || t.root && (name == "true" || name == "false" || name == "null") {
			return
		}
		c := change{t.Span, name}
		if found[i] != (change{}) && found[i] != c {
			c = change{Span: Span{-1, -1}}
		}
		found[i] = c
	}
	exact := func(s Span, t target, allow func(NameRequest) bool) {
		for _, i := range byRange[s] {
			if allow == nil || allow(requests[i]) {
				mark(i, t, requests[i].Suggestion)
			}
		}
	}
	traversal := func(whole Span, steps hcl.Traversal, refStep int) {
		for i, step := range steps {
			s := bounds(step.SourceRange())
			switch a := step.(type) {
			case hcl.TraverseRoot:
				if src.text[s.Start:s.End] == a.Name {
					exact(s, target{s, true, true}, nil)
				}
			case hcl.TraverseAttr:
				r := Span{s.End - len(a.Name), s.End}
				if r.Start < s.Start || src.text[r.Start:r.End] != a.Name {
					continue
				}
				t := target{Span: r}
				exact(r, t, nil)
				exact(s, t, nil)
				for _, j := range byRange[whole] {
					q := requests[j]
					if q.Code == "TFCK_REFERENCE" && i == refStep || q.Code != "TFCK_REFERENCE" && i == len(steps)-1 {
						mark(j, t, q.Suggestion)
					}
				}
			case hcl.TraverseIndex:
				if a.Key.Type() == cty.String {
					if r, ok := src.quoted(s, true, a.Key.AsString()); ok {
						exact(s, target{Span: r}, hiddenName)
					}
				}
			}
		}
		if refStep < 1 || len(steps) <= refStep {
			return
		}
		for _, i := range byRange[whole] {
			q := requests[i]
			labels := strings.Split(q.Suggestion, ".")
			if q.Code != "TFCK_REFERENCE" || len(labels) != refStep+1 {
				continue
			}
			var changed target
			name := ""
			for j, step := range steps[:refStep+1] {
				var old string
				switch a := step.(type) {
				case hcl.TraverseRoot:
					old = a.Name
				case hcl.TraverseAttr:
					old = a.Name
				}
				if old == labels[j] {
					continue
				}
				if old == "" || name != "" || !hclsyntax.ValidIdentifier(labels[j]) {
					name = ""
					break
				}
				s := bounds(step.SourceRange())
				changed = target{Span{s.End - len(old), s.End}, j == 0, j == 0}
				if changed.Start < s.Start || src.text[changed.Start:changed.End] != old {
					name = ""
					break
				}
				name = labels[j]
			}
			if name != "" {
				mark(i, changed, name)
			}
		}
	}
	_ = hclsyntax.VisitAll(src.body, func(node hclsyntax.Node) hcl.Diagnostics {
		if ctx.Err() != nil {
			return nil
		}
		switch n := node.(type) {
		case *hclsyntax.Block:
			for _, i := range providerSite[bounds(n.DefRange())] {
				q := requests[i]
				// Nested provider reports may be anchored at the resource header.
				// Do not guess among repeated spellings or edit block type names.
				_ = hclsyntax.VisitAll(n.Body, func(child hclsyntax.Node) hcl.Diagnostics {
					if a, ok := child.(*hclsyntax.Attribute); ok && a.Name == q.RequestedName {
						mark(i, target{Span: bounds(a.NameRange)}, q.Suggestion)
					}
					return nil
				})
			}
		case *hclsyntax.Attribute:
			r := bounds(n.NameRange)
			if src.text[r.Start:r.End] == n.Name {
				exact(r, target{Span: r}, nil)
				for _, i := range providerSite[bounds(n.Expr.Range())] {
					if q := requests[i]; q.RequestedName == n.Name {
						mark(i, target{Span: r}, q.Suggestion)
					}
				}
			}
		case *hclsyntax.ObjectConsExpr:
			for _, item := range n.Items {
				key := item.KeyExpr.(*hclsyntax.ObjectConsKeyExpr)
				s := bounds(key.Range())
				r, quoted := src.quoted(s, false, "")
				if !quoted {
					r = s
				}
				if key.ForceNonLiteral || !hclsyntax.ValidIdentifier(src.text[r.Start:r.End]) {
					continue
				}
				for _, where := range []Span{s, r} {
					for _, i := range byRange[where] {
						q := requests[i]
						if q.Code != "TFCK_EXTRA" || !keyCollision(n, key, q.Suggestion) {
							mark(i, target{Span: r, bare: !quoted}, q.Suggestion)
						}
					}
				}
			}
		case *hclsyntax.ScopeTraversalExpr:
			refStep := 1 // TFCK_REFERENCE names the declaration, not its final attribute.
			if n.Traversal.RootName() == "data" {
				refStep = 2
			}
			traversal(bounds(n.Range()), n.Traversal, refStep)
		case *hclsyntax.RelativeTraversalExpr:
			traversal(bounds(n.Range()), n.Traversal, -1)
		case *hclsyntax.FunctionCallExpr:
			if strings.TrimPrefix(n.Name, "core::") == "lookup" && !n.ExpandFinal && len(n.Args) == 3 {
				arg := n.Args[1]
				s := bounds(arg.Range())
				if k, ok := unparen(arg).(*hclsyntax.TemplateExpr); ok && k.IsStringLiteral() {
					if r, ok := src.quoted(bounds(k.Range()), false, ""); ok {
						exact(s, target{Span: r}, hiddenName)
					}
				}
			}
		}
		return nil
	})
	return found
}

func hiddenName(q NameRequest) bool { return q.Code == "TFCK_HIDDEN_ATTRIBUTE" }

func (src syntax) quoted(s Span, bracket bool, key string) (Span, bool) {
	raw := src.text[s.Start:s.End]
	if bracket {
		if len(raw) < 4 || raw[0] != '[' || raw[len(raw)-1] != ']' {
			return Span{}, false
		}
		inside := raw[1 : len(raw)-1]
		start := strings.TrimLeft(inside, " \t\r\n")
		s.Start += 1 + len(inside) - len(start)
		raw = strings.TrimRight(start, " \t\r\n")
	}
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' || !hclsyntax.ValidIdentifier(raw[1:len(raw)-1]) || bracket && raw[1:len(raw)-1] != key {
		return Span{}, false
	}
	return Span{s.Start + 1, s.Start + len(raw) - 1}, true
}

func keyCollision(obj *hclsyntax.ObjectConsExpr, key hclsyntax.Expression, name string) bool {
	for _, item := range obj.Items {
		other := item.KeyExpr.(*hclsyntax.ObjectConsKeyExpr)
		if other == key {
			continue
		}
		if k, ok := staticKey(other); !ok || k == name {
			return true
		}
	}
	return false
}

func unparen(e hclsyntax.Expression) hclsyntax.Expression {
	for {
		p, ok := e.(*hclsyntax.ParenthesesExpr)
		if !ok {
			return e
		}
		e = p.Expression
	}
}

func staticKey(k *hclsyntax.ObjectConsKeyExpr) (string, bool) {
	if k.ForceNonLiteral {
		return "", false
	}
	if _, ok := k.Wrapped.(*hclsyntax.ScopeTraversalExpr); !ok {
		if s, ok := k.Wrapped.(*hclsyntax.TemplateExpr); !ok || !s.IsStringLiteral() {
			return "", false
		}
	}
	v, ds := k.Value(nil)
	if ds.HasErrors() || v.Type() != cty.String || !v.IsKnown() || v.IsNull() || v.IsMarked() {
		return "", false
	}
	return v.AsString(), true
}
