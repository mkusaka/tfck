package analysis

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// jsonBody gives arguments of a JSON file the expressions that native syntax
// has, so that checks need to know only one form. Arguments without a template
// stay as they are: some, such as depends_on, hold references as plain text.
type jsonBody struct {
	hcl.Body
	plain []string // Arguments that Terraform does not evaluate: "${x}" is text there.
}

var plainArguments = map[string][]string{
	"variable": {"default", "description", "deprecated"},
	"output":   {"description", "deprecated"},
}

func (b jsonBody) Content(schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Diagnostics) {
	c, ds := b.Body.Content(schema)
	return b.content(c), ds
}

func (b jsonBody) PartialContent(schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Body, hcl.Diagnostics) {
	c, rest, ds := b.Body.PartialContent(schema)
	return b.content(c), jsonBody{rest, b.plain}, ds
}

func (b jsonBody) JustAttributes() (hcl.Attributes, hcl.Diagnostics) {
	attrs, ds := b.Body.JustAttributes()
	return b.attributes(attrs), ds
}

func (b jsonBody) content(c *hcl.BodyContent) *hcl.BodyContent {
	if c != nil {
		b.attributes(c.Attributes)
		for _, block := range c.Blocks {
			block.Body = jsonBody{block.Body, plainArguments[block.Type]}
		}
	}
	return c
}

func (b jsonBody) attributes(attrs hcl.Attributes) hcl.Attributes {
	for _, a := range attrs {
		if slices.Contains(b.plain, a.Name) {
			continue
		}
		if x, template := jsonSyntax(a.Name, a.Expr); template && x != nil {
			a.Expr = x
		}
	}
	return attrs
}

// jsonSyntax converts the value of an argument in JSON. It returns nil for a
// template with an error, and tells whether there is any template inside.
func jsonSyntax(name string, e hcl.Expression) (x hclsyntax.Expression, template bool) {
	x, template = jsonTree(e)
	if x == nil || !template {
		return x, template
	}
	if name == "dynamic" { // Its iterators matter.
		key := &hclsyntax.LiteralValueExpr{Val: cty.StringVal(name), SrcRange: e.Range()}
		simplifySyntax(&hclsyntax.ObjectConsExpr{Items: []hclsyntax.ObjectConsItem{{KeyExpr: key, ValueExpr: x}}, SrcRange: e.Range()})
	} else {
		simplifySyntax(x)
	}
	return x, template
}

func jsonTree(e hcl.Expression) (x hclsyntax.Expression, template bool) {
	at := e.Range()
	if pairs, ds := hcl.ExprMap(e); !ds.HasErrors() {
		out := &hclsyntax.ObjectConsExpr{SrcRange: at, OpenRange: e.StartRange()}
		for _, p := range pairs {
			key, inKey := jsonTree(p.Key)
			value, inValue := jsonTree(p.Value)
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
			x, inside := jsonTree(item)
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
	return x, true
}

// nativeConfig turns the configuration of a provider in JSON into blocks and
// arguments. Only the schema tells them apart, and without one everything but
// dynamic blocks counts as an argument.
func (m *module) nativeConfig(body hcl.Body, resource string) hcl.Body {
	if body == nil {
		return nil
	}
	if _, native := body.(*hclsyntax.Body); native {
		return body
	}
	attrs := attributes(body)
	at := body.MissingItemRange()
	c := jsonBlocks{m.Provider, resource}
	object := &hclsyntax.ObjectConsExpr{SrcRange: at}
	for _, name := range sorted(attrs) {
		x, ok := attrs[name].Expr.(hclsyntax.Expression)
		if !ok {
			if x, _ = jsonSyntax(name, attrs[name].Expr); x == nil {
				return body // Evaluation reports the invalid template.
			}
		}
		key := &hclsyntax.LiteralValueExpr{Val: cty.StringVal(name), SrcRange: attrs[name].NameRange}
		object.Items = append(object.Items, hclsyntax.ObjectConsItem{KeyExpr: key, ValueExpr: x})
	}
	return c.body(object, nil)
}

type jsonBlocks struct {
	schemas  *provider.Registry
	resource string
}

func (c jsonBlocks) body(x *hclsyntax.ObjectConsExpr, path []string) *hclsyntax.Body {
	out := &hclsyntax.Body{Attributes: hclsyntax.Attributes{}, SrcRange: x.SrcRange, EndRange: x.SrcRange}
	out.EndRange.Start = out.EndRange.End
	for _, item := range x.Items {
		name, ok := jsonKey(item)
		if !ok || name == "//" {
			continue
		}
		if name == "dynamic" {
			if labels, ok := labelItems(item.ValueExpr); ok {
				for _, of := range labels {
					if label, ok := jsonKey(of); ok {
						c.add(out, item, "dynamic", []hclsyntax.ObjectConsItem{of}, of.ValueExpr, append(slices.Clip(path), label), true)
					}
				}
				continue
			}
		}
		below := append(slices.Clip(path), name)
		block, labeled := c.schemas.BlockAt(c.resource, below)
		labels, objects := labelItems(item.ValueExpr)
		switch {
		case block && labeled && objects:
			for _, of := range labels {
				c.add(out, item, name, []hclsyntax.ObjectConsItem{of}, of.ValueExpr, below, false)
			}
		case block && c.add(out, item, name, nil, item.ValueExpr, below, false):
		default:
			out.Attributes[name] = &hclsyntax.Attribute{Name: name, Expr: item.ValueExpr, NameRange: item.KeyExpr.Range(), EqualsRange: item.KeyExpr.Range(), SrcRange: hcl.RangeBetween(item.KeyExpr.Range(), item.ValueExpr.Range())}
		}
	}
	return out
}

// labelItems lists the blocks by label of an object, or of a list of objects.
func labelItems(x hclsyntax.Expression) (items []hclsyntax.ObjectConsItem, ok bool) {
	switch x := x.(type) {
	case *hclsyntax.ObjectConsExpr:
		return x.Items, true
	case *hclsyntax.TupleConsExpr:
		for _, element := range x.Exprs {
			object, ok := element.(*hclsyntax.ObjectConsExpr)
			if !ok {
				return nil, false
			}
			items = append(items, object.Items...)
		}
		return items, true
	}
	return nil, false
}

// add makes blocks of an object, or of each object in a list. It refuses other
// values, which the schema check then reports as an argument.
func (c jsonBlocks) add(out *hclsyntax.Body, head hclsyntax.ObjectConsItem, kind string, labels []hclsyntax.ObjectConsItem, value hclsyntax.Expression, path []string, dynamic bool) bool {
	objects := []hclsyntax.Expression{value}
	if list, ok := value.(*hclsyntax.TupleConsExpr); ok {
		objects = list.Exprs
	}
	var blocks hclsyntax.Blocks
	for _, x := range objects {
		if literal, ok := x.(*hclsyntax.LiteralValueExpr); ok && literal.Val.IsNull() {
			continue
		}
		object, ok := x.(*hclsyntax.ObjectConsExpr)
		if !ok {
			return false
		}
		b := &hclsyntax.Block{Type: kind, TypeRange: head.KeyExpr.Range(), OpenBraceRange: object.OpenRange, CloseBraceRange: object.OpenRange}
		for _, label := range labels {
			name, _ := jsonKey(label)
			b.Labels = append(b.Labels, name)
			b.LabelRanges = append(b.LabelRanges, label.KeyExpr.Range())
		}
		if dynamic {
			b.Body = c.dynamic(object, path)
		} else {
			b.Body = c.body(object, path)
		}
		blocks = append(blocks, b)
	}
	out.Blocks = append(out.Blocks, blocks...)
	return true
}

// dynamic reads for_each, iterator, labels and content.
func (c jsonBlocks) dynamic(x *hclsyntax.ObjectConsExpr, path []string) *hclsyntax.Body {
	own := *x
	own.Items = nil
	var content []hclsyntax.ObjectConsItem
	for _, item := range x.Items {
		if name, _ := jsonKey(item); name == "content" {
			content = append(content, item)
		} else {
			own.Items = append(own.Items, item)
		}
	}
	out := jsonBlocks{resource: ""}.body(&own, nil)
	if a := out.Attributes["iterator"]; a != nil {
		if name := literal(a.Expr); name != nil && name.Val.Type() == cty.String && !name.Val.IsNull() {
			a.Expr = &hclsyntax.ScopeTraversalExpr{Traversal: hcl.Traversal{hcl.TraverseRoot{Name: name.Val.AsString(), SrcRange: a.Expr.Range()}}, SrcRange: a.Expr.Range()}
		}
	}
	for _, item := range content {
		c.add(out, item, "content", nil, item.ValueExpr, path, false)
	}
	return out
}

func jsonKey(item hclsyntax.ObjectConsItem) (string, bool) {
	v, ds := item.KeyExpr.Value(nil)
	if ds.HasErrors() || v.Type() != cty.String || v.IsNull() || !v.IsKnown() {
		return "", false
	}
	return v.AsString(), true
}
