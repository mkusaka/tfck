package analysis

import (
	"fmt"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func (m *module) warnCoercion(e hcl.Expression, r hcl.Range, actual, expected cty.Type) {
	if !actual.IsPrimitiveType() || !expected.IsPrimitiveType() || actual.Equals(expected) {
		return
	}
	if text, changed := m.changedNumber(e, expected); changed {
		m.addDetails(provider.Details{Expected: provider.Display(cty.StringVal(text)), Actual: provider.Display(literalString(e))},
			"TFCK_COERCE", "warning", "This number loses digits when it becomes a string", r)
		return
	}
	// A quoted number or boolean is a plain mistake. Other conversions work as
	// written and are only of interest in the strict profile.
	if !m.Strict && !(actual == cty.String && quoted(e)) {
		return
	}
	switch x := unparen(e).(type) {
	case *hclsyntax.TemplateWrapExpr:
		if actual == cty.Number && expected == cty.String {
			return
		}
		m.warnCoercion(x.Wrapped, r, actual, expected)
		return
	case *hclsyntax.FunctionCallExpr:
		switch strings.TrimPrefix(x.Name, "core::") {
		case "tostring", "tonumber", "tobool":
			return
		}
	}
	m.addDetails(provider.Details{Expected: expected.FriendlyName(), Actual: actual.FriendlyName()},
		"TFCK_COERCE", m.styleSeverity(), "Implicit primitive conversion", r)
}

// styleSeverity is for code that works as written.
func (m *module) styleSeverity() string {
	if m.Strict {
		return "warning"
	}
	return "info"
}

func (m *module) checkResourceCoercion(schema cty.Type, key string, e hcl.Expression, v cty.Value) {
	if !schema.IsObjectType() || !schema.HasAttribute(key) || !v.Type().IsPrimitiveType() || v.IsNull() {
		return
	}
	t := schema.AttributeType(key)
	if t.IsPrimitiveType() && !v.Type().Equals(t) {
		if _, err := convert.Convert(v, t); err == nil {
			m.warnCoercion(e, e.Range(), v.Type(), t)
		}
	}
}

func (w *fallbackWalker) checkConditionalCoercion(x *hclsyntax.ConditionalExpr) {
	if !w.Strict {
		return
	}
	a, b := w.conditionalArmType(x.TrueResult), w.conditionalArmType(x.FalseResult)
	if !a.IsPrimitiveType() || !b.IsPrimitiveType() || a.Equals(b) {
		return
	}
	if t, _ := convert.UnifyUnsafe([]cty.Type{a, b}); t != cty.NilType {
		w.warnCoercion(x.TrueResult, x.TrueResult.Range(), a, t)
		w.warnCoercion(x.FalseResult, x.FalseResult.Range(), b, t)
	}
}

func (w *fallbackWalker) conditionalArmType(e hcl.Expression) cty.Type {
	t := w.staticType(e)
	if w.nested == 0 {
		// A traversal can recover a primitive from the provider schema and
		// distinguish a known null from an unknown of the same type.
		if tr, ds := hcl.AbsTraversalForExpr(unparen(e)); !ds.HasErrors() {
			if v, ds := tr.TraverseAbs(w.ctx); !ds.HasErrors() {
				if v.IsNull() {
					return cty.DynamicPseudoType
				}
				return v.Type()
			}
		}
		f := w.proof(e)
		if f.Null {
			return cty.DynamicPseudoType
		}
		if t == cty.DynamicPseudoType && f.Type.IsPrimitiveType() {
			return f.Type
		}
	}
	return t
}

func (m *module) keySeverity() string {
	if m.Strict {
		return "error"
	}
	return "warning"
}

// Inspect only source keys, not keys taken from evaluated inputs or instances.
func (m *module) checkLiteralExtras(e hcl.Expression, t cty.Type) {
	switch x := unparen(e).(type) {
	case *hclsyntax.ObjectConsExpr:
		if !t.IsObjectType() && !t.IsMapType() {
			return
		}
		for _, item := range x.Items {
			if t.IsMapType() {
				m.checkLiteralExtras(item.ValueExpr, t.ElementType())
				continue
			}
			k, ok := staticObjectKey(item.KeyExpr.(*hclsyntax.ObjectConsKeyExpr))
			if !ok {
				continue
			}
			if !t.HasAttribute(k) {
				m.addDetails(attributeDetails(t, k), "TFCK_EXTRA", m.keySeverity(), fmt.Sprintf("Unexpected literal object attribute %q", k), item.KeyExpr.Range())
				continue
			}
			m.checkLiteralExtras(item.ValueExpr, t.AttributeType(k))
		}
	case *hclsyntax.TupleConsExpr:
		if t.IsListType() || t.IsSetType() {
			for _, item := range x.Exprs {
				m.checkLiteralExtras(item, t.ElementType())
			}
		} else if t.IsTupleType() && len(x.Exprs) == t.Length() {
			for i, item := range x.Exprs {
				m.checkLiteralExtras(item, t.TupleElementType(i))
			}
		}
	}
}

func quoted(e hcl.Expression) bool {
	t, ok := unparen(e).(*hclsyntax.TemplateExpr)
	return ok && t.IsStringLiteral()
}

func literalString(e hcl.Expression) cty.Value {
	v, _ := e.Value(nil)
	s, err := provider.Text(v)
	if err != nil {
		return cty.NilVal
	}
	return s
}

// changedNumber finds a literal such as 1.10 whose string form is not what was
// written: as a version it becomes "1.1".
func (m *module) changedNumber(e hcl.Expression, expected cty.Type) (text string, changed bool) {
	e = unparen(e)
	number := e
	if minus, ok := e.(*hclsyntax.UnaryOpExpr); ok && minus.Op == hclsyntax.OpNegate {
		number = minus.Val
	}
	x, ok := number.(*hclsyntax.LiteralValueExpr)
	if !ok || !x.Val.IsKnown() || expected != cty.String || x.Val.IsNull() || x.Val.Type() != cty.Number || !e.Range().CanSliceBytes(m.sources[e.Range().Filename]) {
		return "", false
	}
	text = string(number.Range().SliceBytes(m.sources[e.Range().Filename]))
	if number != e {
		text = "-" + text
	}
	s := literalString(e)
	return text, s != cty.NilVal && s.AsString() != text
}
