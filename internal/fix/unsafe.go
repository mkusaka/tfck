package fix

import (
	"context"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func unsafeCode(code string) bool {
	switch code {
	case "TFCK_COMPARE", "TFCK_TRY", "TFCK_LOOKUP", "TFCK_NULL_BRANCH", "TFCK_CONVERSION", "TFCK_DUPLICATE_KEY", "TFCK_COERCE":
		return true
	}
	return false
}

// constant accepts only expressions without evaluation side effects, marks, or
// dependencies. In particular, a function with no variables is not a literal.
func constant(e hclsyntax.Expression) bool {
	switch n := unparen(e).(type) {
	case *hclsyntax.LiteralValueExpr:
		return true
	case *hclsyntax.TemplateExpr:
		return n.IsStringLiteral()
	case *hclsyntax.UnaryOpExpr:
		return constant(n.Val)
	case *hclsyntax.TupleConsExpr:
		for _, v := range n.Exprs {
			if !constant(v) {
				return false
			}
		}
		return true
	case *hclsyntax.ObjectConsExpr:
		for _, item := range n.Items {
			if _, ok := staticKey(item.KeyExpr.(*hclsyntax.ObjectConsKeyExpr)); !ok || !constant(item.ValueExpr) {
				return false
			}
		}
		return true
	}
	return false
}

func constantValue(e hclsyntax.Expression) cty.Value {
	if constant(e) {
		v, ds := e.Value(nil)
		if !ds.HasErrors() && v != cty.NilVal && v.IsWhollyKnown() && !v.ContainsMarked() {
			return v
		}
	}
	return cty.NilVal
}

func unwrapRange(whole Span, expr hclsyntax.Expression) []change {
	kept := bounds(expr.Range())
	var prefix, suffix string
	if _, ok := expr.(*hclsyntax.UnaryOpExpr); ok {
		prefix, suffix = "(", ")"
	}
	changes := []change{{Span{whole.Start, kept.Start}, prefix}}
	if kept.End < whole.End || suffix != "" {
		changes = append(changes, change{Span{kept.End, whole.End}, suffix})
	}
	return changes
}

// lengthComparison rewrites x == [] and x != {}, which compare a tuple or an
// object with a collection, to a test of the length.
func lengthComparison(x *hclsyntax.BinaryOpExpr) []change {
	if x.Op != hclsyntax.OpEqual && x.Op != hclsyntax.OpNotEqual {
		return nil
	}
	empty := func(e hclsyntax.Expression) bool {
		switch e := unparen(e).(type) {
		case *hclsyntax.TupleConsExpr:
			return len(e.Exprs) == 0
		case *hclsyntax.ObjectConsExpr:
			return len(e.Items) == 0
		}
		return false
	}
	value, constant := x.LHS, x.RHS
	if empty(value) {
		value, constant = constant, value
	}
	if !empty(constant) || empty(value) {
		return nil
	}
	at := bounds(value.Range())
	changes := []change{{Span{at.Start, at.Start}, "length("}, {Span{at.End, at.End}, ")"}, {bounds(constant.Range()), "0"}}
	slices.SortFunc(changes, func(a, b change) int { return a.Start - b.Start })
	return changes
}

func (src syntax) unsafe(ctx context.Context, findings []finding) {
	if src.body == nil || len(findings) == 0 {
		return
	}
	tokens, _ := hclsyntax.LexConfig([]byte(src.text), "", hcl.InitialPos)
	var comments []Span
	for _, t := range tokens {
		if t.Type == hclsyntax.TokenComment {
			comments = append(comments, bounds(t.Range))
		}
	}
	byRange := map[Span][]int{}
	for i, f := range findings {
		byRange[f.site] = append(byRange[f.site], i)
	}
	mark := func(s Span, code string, changes []change, allowed func(analysis.Diagnostic) bool) {
		for _, c := range changes {
			for _, comment := range comments {
				if c.Start < comment.End && comment.Start < c.End {
					return
				}
			}
		}
		for _, i := range byRange[s] {
			if d := findings[i].diagnostic; d.Code == code && (allowed == nil || allowed(d)) {
				findings[i].changes = changes
			}
		}
	}
	conditionalTargets := map[Span]string{}
	_ = hclsyntax.VisitAll(src.body, func(node hclsyntax.Node) hcl.Diagnostics {
		if ctx.Err() != nil {
			return nil
		}
		s := bounds(node.Range())
		if e, ok := node.(hclsyntax.Expression); ok {
			if x, ok := e.(*hclsyntax.BinaryOpExpr); ok {
				if changes := lengthComparison(x); changes != nil {
					mark(s, "TFCK_COMPARE", changes, nil)
				}
			}
			for _, i := range byRange[s] {
				d := findings[i].diagnostic
				target, arm := conditionalTargets[s]
				if d.Code != "TFCK_COERCE" || arm && target != d.Expected {
					continue
				}
				v := constantValue(e)
				if v == cty.NilVal || v.IsNull() || !v.Type().IsPrimitiveType() || v.Type().FriendlyName() != d.Actual {
					continue
				}
				t := map[string]cty.Type{"number": cty.Number, "bool": cty.Bool, "string": cty.String}[d.Expected]
				if t != cty.NilType && !t.Equals(v.Type()) {
					if _, err := convert.Convert(v, t); err == nil {
						findings[i].changes = []change{{Span{s.Start, s.Start}, "to" + d.Expected + "("}, {Span{s.End, s.End}, ")"}}
					}
				}
			}
		}
		switch n := node.(type) {
		case *hclsyntax.FunctionCallExpr:
			args := n.Args
			if n.ExpandFinal {
				break
			}
			switch strings.TrimPrefix(n.Name, "core::") {
			case "try":
				for i := 1; i < len(args); i++ {
					site := bounds(args[i].Range())
					if len(byRange[site]) == 0 {
						continue
					}
					allLiterals := true
					for _, e := range args[i:] {
						allLiterals = allLiterals && constantValue(e) != cty.NilVal
					}
					if !allLiterals {
						continue
					}
					winner := args[i-1]
					kept := bounds(winner.Range())
					if constantValue(winner) != cty.NilVal {
						if i == 1 {
							mark(site, "TFCK_TRY", unwrapRange(s, winner), nil)
						} else {
							mark(site, "TFCK_TRY", []change{{Span{kept.End, n.CloseParenRange.Start.Byte}, ""}}, nil)
						}
					}
				}
			case "lookup":
				if len(args) != 3 || len(byRange[bounds(args[2].Range())]) == 0 || constantValue(args[2]) == cty.NilVal {
					break
				}
				obj, key := constantValue(args[0]), constantValue(args[1])
				if obj != cty.NilVal && obj.Type().IsObjectType() && key != cty.NilVal && key.Type() == cty.String && !key.IsNull() && obj.Type().HasAttribute(key.AsString()) {
					a, b := bounds(args[0].Range()), bounds(args[1].Range())
					mark(bounds(args[2].Range()), "TFCK_LOOKUP", []change{{Span{s.Start, a.Start}, "("}, {Span{a.End, b.Start}, ")["}, {Span{b.End, s.End}, "]"}}, nil)
				}
			case "tostring", "tonumber", "tobool", "toset", "tolist", "tomap":
				if len(args) == 1 {
					mark(s, "TFCK_CONVERSION", unwrapRange(s, args[0]), func(d analysis.Diagnostic) bool { return d.IdentityConversion })
				}
			}
		case *hclsyntax.ConditionalExpr:
			a, b := bounds(n.TrueResult.Range()), bounds(n.FalseResult.Range())
			if len(byRange[a])+len(byRange[b]) == 0 {
				break
			}
			x, y := constantValue(n.TrueResult), constantValue(n.FalseResult)
			conditionalTargets[a], conditionalTargets[b] = "", ""
			if x == cty.NilVal || y == cty.NilVal {
				break
			}
			// Require input-independent arm types. String unification also keeps
			// HCL's refinements for an unknown condition (no numeric arm bounds).
			if !x.IsNull() && !y.IsNull() && x.Type().IsPrimitiveType() && y.Type().IsPrimitiveType() {
				if inferred, _ := convert.UnifyUnsafe([]cty.Type{x.Type(), y.Type()}); inferred == cty.String {
					conditionalTargets[a], conditionalTargets[b] = "string", "string"
				}
			}
			c, ok := unparen(n.Condition).(*hclsyntax.BinaryOpExpr)
			if !ok || c.Op != hclsyntax.OpEqual && c.Op != hclsyntax.OpNotEqual || !constant(c.LHS) || !constant(c.RHS) || !x.Type().Equals(y.Type()) {
				break
			}
			v, ds := c.Value(nil)
			if ds.HasErrors() || !v.IsKnown() || v.IsNull() || v.IsMarked() || v.Type() != cty.Bool {
				break
			}
			if v.True() {
				mark(b, "TFCK_NULL_BRANCH", unwrapRange(s, n.TrueResult), nil)
			} else {
				mark(a, "TFCK_NULL_BRANCH", unwrapRange(s, n.FalseResult), nil)
			}
		case *hclsyntax.ObjectConsExpr:
			var keys []string
			for _, item := range n.Items {
				key, ok := staticKey(item.KeyExpr.(*hclsyntax.ObjectConsKeyExpr))
				if !ok {
					return nil
				}
				keys = append(keys, key)
			}
			for i, item := range n.Items {
				site := bounds(item.KeyExpr.Range())
				if len(byRange[site]) == 0 {
					continue
				}
				var changes []change
				for j, earlier := range n.Items[:i] {
					if keys[j] != keys[i] {
						continue
					}
					if constantValue(earlier.ValueExpr) == cty.NilVal {
						changes = nil
						break
					}
					changes = append(changes, change{Span{earlier.KeyExpr.StartRange().Start.Byte, n.Items[j+1].KeyExpr.StartRange().Start.Byte}, ""})
				}
				for _, j := range keys[i+1:] {
					if j == keys[i] { // Every duplicate finding needs the same atomic edit.
						changes = nil
						break
					}
				}
				if len(changes) != 0 {
					mark(site, "TFCK_DUPLICATE_KEY", changes, nil)
				}
			}
		}
		return nil
	})
}
