package analysis

import (
	"bytes"
	"math"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// Empty expansions have no runtime values. Declaration errors are still
// statically visible, including under try and can. Avoid evaluating the
// expression or inventing a synthetic provider instance.
func (m *module) checkStaticReferences(attrs hcl.Attributes, scope bindings) {
	for _, name := range sorted(attrs) {
		switch name {
		case "count", "for_each", "provider", "providers", "source", "version", "lifecycle":
			continue
		}
		m.checkReferenceExpr(attrs[name].Expr, scope)
	}
}

func (m *module) checkReferenceExpr(expr hcl.Expression, scope bindings) {
	m.checkObjectReferences(expr, scope)
	for _, tr := range expr.Variables() {
		if _, ok := scope[tr.RootName()]; ok {
			continue
		}
		key := referenceKey(tr)
		if _, scoped := scope[key]; !scoped && key != "" && m.items[key] == nil {
			m.undeclared(key, tr.SourceRange())
		}
	}
}

func referenceKey(tr hcl.Traversal) string {
	if len(tr) < 2 {
		return ""
	}
	attr, ok := tr[1].(hcl.TraverseAttr)
	if !ok {
		return ""
	}
	root := tr.RootName()
	key := root + "." + attr.Name
	switch root {
	case "path", "terraform", "count", "each", "self", "resource", "action", "list":
		return ""
	case "data", "ephemeral":
		if len(tr) > 2 {
			if item, ok := tr[2].(hcl.TraverseAttr); ok {
				return key + "." + item.Name
			}
		}
		return ""
	}
	return key
}

func (m *module) undeclared(key string, r hcl.Range) {
	if safeAddress(key) != key {
		m.add("TFCK_REFERENCE", "error", "Undeclared reference", r)
		return
	}
	root, _, _ := strings.Cut(key, ".")
	kind := "resource"
	switch root {
	case "var":
		kind = "variable"
	case "data", "ephemeral", "module", "local", "action":
		kind = root
	}
	var candidates []string
	for candidate, d := range m.items {
		if kind == "local" && d.block == nil || d.block != nil && d.block.Type == kind {
			candidates = append(candidates, candidate)
		}
	}
	suggestion, ambiguous := provider.ClosestMatch(key, candidates)
	prefix := key[:strings.LastIndexByte(key, '.')+1]
	details := provider.Details{Suggestion: strings.TrimPrefix(suggestion, prefix), AmbiguousSuggestion: ambiguous}
	message := "Undeclared reference " + key
	if m.recovers(r) {
		message += ". try and can cannot catch an undeclared name."
	}
	m.addDetails(details, "TFCK_REFERENCE", "error", message, r)
}

// recovers reports whether try or can stands before a place on its line.
func (m *module) recovers(r hcl.Range) bool {
	src := m.sources[r.Filename]
	before := src[:min(len(src), max(0, r.Start.Byte))]
	line := before[bytes.LastIndexByte(before, '\n')+1:]
	return bytes.Contains(line, []byte("try(")) || bytes.Contains(line, []byte("can("))
}

// Nested provider arguments can have names such as source or version, so
// the top-level meta-argument exclusions do not apply inside these bodies.
func (m *module) checkNestedReferences(body hcl.Body, scope bindings) {
	native, ok := body.(*hclsyntax.Body)
	if !ok {
		return
	}
	for _, block := range native.Blocks {
		if m.ctx.Err() != nil {
			return
		}
		if block.Type == "dynamic" && len(block.Labels) == 1 {
			attrs := m.attributesOf(block.Body)
			if a := attrs["for_each"]; a != nil {
				m.checkReferenceExpr(a.Expr, scope)
			}
			// The iterator is visible only to labels and content.
			iter := dynamicIterator(block.Labels[0], attrs)
			inner := iteratorScope(scope, iter, cty.DynamicVal)
			if labels := attrs["labels"]; labels != nil {
				m.checkReferenceExpr(labels.Expr, inner)
			}
			m.checkNestedReferences(block.Body, inner)
			continue
		}
		if block.Type == "lifecycle" {
			// ignore_changes paths are relative to the resource, not declarations.
			attrs := attributes(block.Body)
			delete(attrs, "ignore_changes")
			delete(attrs, "replace_triggered_by") // Checked against the declaration schema, not its value.
			m.checkStaticReferences(attrs, scope)
			m.checkNestedReferences(block.Body, scope)
			continue
		}
		m.checkNestedBody(block.Body, scope, keywordArguments[block.Type]...)
	}
}

// The values of these arguments are bare words, not references.
var keywordArguments = map[string][]string{
	"action_trigger": {"events", "on_failure"},
	"provisioner":    {"when", "on_failure"},
}

func (m *module) checkNestedBody(body hcl.Body, scope bindings, keywords ...string) {
	attrs := m.attributesOf(body)
	for _, name := range sorted(attrs) {
		if !slices.Contains(keywords, name) {
			m.checkReferenceExpr(attrs[name].Expr, scope)
		}
	}
	m.checkNestedReferences(body, scope)
}

// simplifySyntax rewrites once after parsing what would otherwise give each
// check several forms of the same meaning: resource.TYPE.NAME becomes
// TYPE.NAME, and operands lose their parentheses. An iterator named resource
// hides the long form, so its body stays as written. Values of arguments keep
// parentheses, since Terraform rejects them around static references.
func simplifySyntax(n hclsyntax.Node) {
	_ = hclsyntax.Walk(n, &syntaxSimplifier{})
}

type syntaxSimplifier struct {
	hidden int
	json   map[*hclsyntax.ObjectConsExpr]bool // Dynamic blocks in JSON whose iterator is named resource.
}

func bareOperand(e *hclsyntax.Expression) {
	for {
		switch x := (*e).(type) {
		case *hclsyntax.ParenthesesExpr:
			*e = x.Expression
			continue
		case *hclsyntax.TupleConsExpr:
			for i := range x.Exprs {
				bareOperand(&x.Exprs[i])
			}
		case *hclsyntax.ObjectConsExpr:
			for i := range x.Items {
				bareOperand(&x.Items[i].ValueExpr)
			}
		}
		return
	}
}

func bareOperands(n hclsyntax.Node) {
	switch x := n.(type) {
	case *hclsyntax.BinaryOpExpr:
		bareOperand(&x.LHS)
		bareOperand(&x.RHS)
	case *hclsyntax.UnaryOpExpr:
		bareOperand(&x.Val)
	case *hclsyntax.ConditionalExpr:
		bareOperand(&x.Condition)
		bareOperand(&x.TrueResult)
		bareOperand(&x.FalseResult)
	case *hclsyntax.FunctionCallExpr:
		for i := range x.Args {
			bareOperand(&x.Args[i])
		}
	case *hclsyntax.IndexExpr:
		bareOperand(&x.Collection)
		bareOperand(&x.Key)
	case *hclsyntax.RelativeTraversalExpr:
		bareOperand(&x.Source)
	case *hclsyntax.SplatExpr:
		bareOperand(&x.Source)
	case *hclsyntax.ForExpr:
		for _, e := range []*hclsyntax.Expression{&x.CollExpr, &x.KeyExpr, &x.ValExpr, &x.CondExpr} {
			bareOperand(e)
		}
	case *hclsyntax.TemplateExpr:
		for i := range x.Parts {
			bareOperand(&x.Parts[i])
		}
	}
}

func (w *syntaxSimplifier) hides(n hclsyntax.Node) bool {
	switch x := n.(type) {
	case hclsyntax.ChildScope: // Of a for expression, without its collection.
		_, hidden := x.LocalNames["resource"]
		return hidden
	case *hclsyntax.ObjectConsExpr:
		return w.json[x]
	case *hclsyntax.Block:
		return x.Type == "dynamic" && len(x.Labels) == 1 && dynamicIterator(x.Labels[0], attributes(x.Body)) == "resource"
	}
	return false
}

func (w *syntaxSimplifier) Enter(n hclsyntax.Node) hcl.Diagnostics {
	bareOperands(n)
	if x, ok := n.(*hclsyntax.LiteralValueExpr); ok && provider.Huge(x.Val) {
		// Conversions to a string can happen anywhere, and would take seconds.
		x.Val = cty.UnknownVal(cty.Number).RefineNotNull()
	}
	var steps hcl.Traversal
	switch x := n.(type) {
	case *hclsyntax.ScopeTraversalExpr:
		steps = x.Traversal
	case *hclsyntax.RelativeTraversalExpr:
		steps = x.Traversal
	}
	for i := range steps {
		if step, ok := steps[i].(hcl.TraverseIndex); ok && provider.Huge(step.Key) {
			step.Key = cty.NumberIntVal(math.MaxInt64) // Nothing has this index either.
			steps[i] = step
		}
	}
	if x, ok := n.(*hclsyntax.ObjectConsExpr); ok {
		w.markJSON(x)
	}
	if w.hides(n) {
		w.hidden++
	}
	if x, ok := n.(*hclsyntax.ScopeTraversalExpr); ok && w.hidden == 0 && len(x.Traversal) > 2 && x.Traversal.RootName() == "resource" {
		a, isType := x.Traversal[1].(hcl.TraverseAttr)
		if _, isName := x.Traversal[2].(hcl.TraverseAttr); isType && isName {
			x.Traversal = append(hcl.Traversal{hcl.TraverseRoot{Name: a.Name, SrcRange: a.SrcRange}}, x.Traversal[2:]...)
		}
	}
	return nil
}

// markJSON looks below the key dynamic of an object.
func (w *syntaxSimplifier) markJSON(x *hclsyntax.ObjectConsExpr) {
	for _, item := range x.Items {
		if name, _ := jsonKey(item); name != "dynamic" {
			continue
		}
		blocks, _ := labelItems(item.ValueExpr)
		for _, of := range blocks {
			label, _ := jsonKey(of)
			objects := []hclsyntax.Expression{of.ValueExpr}
			if list, ok := of.ValueExpr.(*hclsyntax.TupleConsExpr); ok {
				objects = list.Exprs
			}
			for _, e := range objects {
				object, ok := e.(*hclsyntax.ObjectConsExpr)
				if !ok {
					continue
				}
				iterator := label
				for _, own := range object.Items {
					if name, _ := jsonKey(own); name == "iterator" {
						if text := literal(own.ValueExpr); text != nil && text.Val.Type() == cty.String && !text.Val.IsNull() {
							iterator = text.Val.AsString()
						}
					}
				}
				if iterator == "resource" {
					if w.json == nil {
						w.json = map[*hclsyntax.ObjectConsExpr]bool{}
					}
					w.json[object] = true
				}
			}
		}
	}
}

func (w *syntaxSimplifier) Exit(n hclsyntax.Node) hcl.Diagnostics {
	if w.hides(n) {
		w.hidden--
	}
	return nil
}
