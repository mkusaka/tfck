package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// jsonBody gives arguments of a JSON file the expressions that native syntax
// has, so that checks need to know only one form. Arguments without a template
// stay as they are: some, such as depends_on, hold references as plain text.
type jsonBody struct{ hcl.Body }

func (b jsonBody) Content(schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Diagnostics) {
	c, ds := b.Body.Content(schema)
	return jsonContent(c), ds
}

func (b jsonBody) PartialContent(schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Body, hcl.Diagnostics) {
	c, rest, ds := b.Body.PartialContent(schema)
	return jsonContent(c), jsonBody{rest}, ds
}

func (b jsonBody) JustAttributes() (hcl.Attributes, hcl.Diagnostics) {
	attrs, ds := b.Body.JustAttributes()
	return jsonAttributes(attrs), ds
}

func jsonContent(c *hcl.BodyContent) *hcl.BodyContent {
	if c != nil {
		jsonAttributes(c.Attributes)
		for _, b := range c.Blocks {
			b.Body = jsonBody{b.Body}
		}
	}
	return c
}

func jsonAttributes(attrs hcl.Attributes) hcl.Attributes {
	for _, a := range attrs {
		if x, template := jsonSyntax(a.Expr); template && x != nil {
			a.Expr = x
		}
	}
	return attrs
}

// jsonSyntax converts a JSON expression. It returns nil for a template with an
// error, and tells whether there is any template inside.
func jsonSyntax(e hcl.Expression) (x hclsyntax.Expression, template bool) {
	at := e.Range()
	if pairs, ds := hcl.ExprMap(e); !ds.HasErrors() {
		out := &hclsyntax.ObjectConsExpr{SrcRange: at, OpenRange: e.StartRange()}
		for _, p := range pairs {
			key, inKey := jsonSyntax(p.Key)
			value, inValue := jsonSyntax(p.Value)
			if key == nil || value == nil {
				return nil, true
			}
			out.Items = append(out.Items, hclsyntax.ObjectConsItem{KeyExpr: &hclsyntax.ObjectConsKeyExpr{Wrapped: key}, ValueExpr: value})
			template = template || inKey || inValue
		}
		return out, template
	}
	if items, ds := hcl.ExprList(e); !ds.HasErrors() {
		out := &hclsyntax.TupleConsExpr{SrcRange: at, OpenRange: e.StartRange()}
		for _, item := range items {
			x, inside := jsonSyntax(item)
			if x == nil {
				return nil, true
			}
			out.Exprs = append(out.Exprs, x)
			template = template || inside
		}
		return out, template
	}
	v, ds := e.Value(nil)
	if ds.HasErrors() {
		return nil, true
	}
	if v.Type() != cty.String || v.IsNull() {
		return &hclsyntax.LiteralValueExpr{Val: v, SrcRange: at}, false
	}
	text := v.AsString()
	if !strings.Contains(text, "${") && !strings.Contains(text, "%{") {
		return &hclsyntax.TemplateExpr{Parts: []hclsyntax.Expression{&hclsyntax.LiteralValueExpr{Val: v, SrcRange: at}}, SrcRange: at}, false
	}
	start := at.Start
	start.Byte++
	start.Column++
	x, ds = hclsyntax.ParseTemplate([]byte(text), at.Filename, start)
	if ds.HasErrors() {
		return nil, true
	}
	if whole, ok := x.(*hclsyntax.TemplateWrapExpr); ok {
		x = whole.Wrapped
	}
	simplifySyntax(x)
	return x, true
}
