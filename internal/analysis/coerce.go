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
	if !m.Strict || !actual.IsPrimitiveType() || !expected.IsPrimitiveType() || actual.Equals(expected) {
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
		"TFCK_COERCE", "warning", "Implicit primitive conversion", r)
}

func (m *module) checkResourceCoercion(schema cty.Type, key string, e hcl.Expression, v cty.Value) {
	if !m.Strict || !schema.IsObjectType() || !schema.HasAttribute(key) || !v.Type().IsPrimitiveType() || v.IsNull() {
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
