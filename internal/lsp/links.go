package lsp

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Links lead out of a file: into a called module, or to a file on disk.

type extentRange struct{ start, end int }

func (r extentRange) contains(pos int) bool { return r.start <= pos && pos <= r.end }

type moduleCall struct {
	name, source string
	at           extentRange // The source string without quotes.
	version      string
	arguments    []symbol
	// from is the source of the whole call, which another file can have.
	from string
}

func (c moduleCall) local() bool {
	return strings.HasPrefix(c.source, "./") || strings.HasPrefix(c.source, "../")
}

type outputRef struct {
	call, name string
	at         extentRange
}

// pathRef is the part after ${path.module}/ in the argument of a function that
// reads a file.
type pathRef struct {
	path string
	at   extentRange
}

func traversalName(step hcl.Traverser) string {
	if a, ok := step.(hcl.TraverseAttr); ok {
		return a.Name
	}
	return ""
}

func literal(e hcl.Expression) (string, bool) {
	v, ds := e.Value(nil)
	if ds.HasErrors() || v.Type() != cty.String || v.IsNull() || !v.IsKnown() {
		return "", false
	}
	return v.AsString(), true
}

// unwrapped returns the string itself of "${"text"}" and ("text").
func unwrapped(e hcl.Expression) hcl.Expression {
	for {
		switch x := e.(type) {
		case *hclsyntax.TemplateWrapExpr:
			e = x.Wrapped
		case *hclsyntax.ParenthesesExpr:
			e = x.Expression
		default:
			return e
		}
	}
}

func (idx *index) call(name string, attrs hcl.Attributes) {
	call := moduleCall{name: name}
	for _, a := range attrs {
		switch a.Name {
		case "source":
			if text, ok := literal(a.Expr); ok {
				if start, end, ok := idx.raw(text, unwrapped(a.Expr).Range()); ok {
					call.source, call.at = text, extentRange{start, end}
				}
			}
		case "version":
			call.version, _ = literal(a.Expr)
		case "providers", "for_each", "count", "depends_on":
		default:
			if start, end, ok := idx.raw(a.Name, a.NameRange); ok {
				call.arguments = append(call.arguments, symbol{name: a.Name, start: start, end: end})
			}
		}
	}
	idx.calls = append(idx.calls, call)
}

// outputReference records NAME in module.CALL.NAME and module.CALL[KEY].NAME.
func (idx *index) outputReference(t hcl.Traversal) {
	if t.RootName() != "module" || len(t) < 3 {
		return
	}
	step := t[2]
	if _, indexed := step.(hcl.TraverseIndex); indexed && len(t) > 3 {
		step = t[3]
	}
	idx.output(traversalName(t[1]), step)
}

func (idx *index) output(call string, step hcl.Traverser) {
	a, ok := step.(hcl.TraverseAttr)
	if !ok || call == "" {
		return
	}
	end := idx.escapes.Raw(a.SrcRange.End.Byte)
	start := end - len(a.Name)
	if start >= 0 && end <= len(idx.text) && idx.text[start:end] == a.Name {
		idx.outputs = append(idx.outputs, outputRef{call, a.Name, extentRange{start, end}})
	} else {
		idx.unlocated = true
	}
}

// splat covers module.CALL[*].NAME.
func (idx *index) splat(x *hclsyntax.SplatExpr) {
	source, ok := x.Source.(*hclsyntax.ScopeTraversalExpr)
	each, ok2 := x.Each.(*hclsyntax.RelativeTraversalExpr)
	if ok && ok2 && len(source.Traversal) == 2 && source.Traversal.RootName() == "module" && len(each.Traversal) > 0 {
		idx.output(traversalName(source.Traversal[1]), each.Traversal[0])
	}
}

// provider declares provider.TYPE or provider.TYPE.ALIAS.
func (idx *index) provider(b *hcl.Block, attrs hcl.Attributes) {
	if a := attrs["alias"]; a != nil {
		if alias, ok := literal(a.Expr); ok {
			idx.named("provider."+b.Labels[0]+".", alias, a.Expr.Range(), true, nil)
		}
		return
	}
	idx.named("provider.", b.Labels[0], b.LabelRanges[0], true, nil)
}

// providerReference handles provider = TYPE.ALIAS and the values of
// providers = {...}, which look like resource addresses.
func (idx *index) providerReference(argument string, e hcl.Expression) bool {
	reference := func(e hcl.Expression) bool {
		tr, ok := absTraversal(e)
		if !ok || len(tr) > 2 {
			return false
		}
		last := tr[len(tr)-1].SourceRange()
		name, prefix := tr.RootName(), "provider."
		if len(tr) == 2 {
			prefix += name + "."
			if name = traversalName(tr[1]); name == "" {
				return false
			}
			last.Start.Byte = last.End.Byte - len(name)
		}
		return idx.named(prefix, name, last, false, nil) != nil
	}
	switch argument {
	case "provider":
		return reference(e)
	case "providers":
		pairs, ds := hcl.ExprMap(e)
		if ds.HasErrors() {
			return false
		}
		for _, pair := range pairs {
			reference(pair.Value)
		}
		return true
	}
	return false
}

func (idx *index) filePath(x *hclsyntax.FunctionCallExpr) {
	switch strings.TrimPrefix(x.Name, "core::") {
	case "file", "fileexists", "fileset", "filebase64", "filebase64sha256", "filebase64sha512", "filemd5", "filesha1", "filesha256", "filesha512", "templatefile":
	default:
		return
	}
	if len(x.Args) == 0 {
		return
	}
	t, ok := x.Args[0].(*hclsyntax.TemplateExpr)
	if !ok || len(t.Parts) != 2 {
		return
	}
	root, ok := t.Parts[0].(*hclsyntax.ScopeTraversalExpr)
	if !ok || len(root.Traversal) != 2 || root.Traversal.RootName() != "path" || traversalName(root.Traversal[1]) != "module" {
		return
	}
	text, ok := literal(t.Parts[1])
	if !ok || !strings.HasPrefix(text, "/") {
		return
	}
	if start, end, ok := idx.raw(text, t.Parts[1].Range()); ok {
		idx.paths = append(idx.paths, pathRef{text[1:], extentRange{start + 1, end}})
	}
}

// parseTest indexes a test file, which sets variables and refers to objects of
// the module under test. A run can name another module, which it then calls.
func (idx *index) parseTest(name string) *index {
	f, _ := hclparse.NewParser().ParseHCL([]byte(idx.text), name)
	if f == nil {
		return idx
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return idx
	}
	variables := func(blocks hclsyntax.Blocks) {
		for _, b := range blocks {
			if b.Type == "variables" {
				for _, a := range b.Body.Attributes {
					idx.named("var.", a.Name, a.NameRange, false, nil)
				}
			}
		}
	}
	variables(body.Blocks)
	for _, b := range body.Blocks {
		if i := slices.IndexFunc(b.Body.Blocks, func(x *hclsyntax.Block) bool { return x.Type == "module" }); i >= 0 {
			idx.testedModule(b, b.Body.Blocks[i])
			continue
		}
		variables(b.Body.Blocks)
		_ = hclsyntax.VisitAll(b.Body, func(n hclsyntax.Node) hcl.Diagnostics {
			if a, ok := n.(*hclsyntax.Attribute); ok {
				idx.references(a.Expr)
			}
			return nil
		})
	}
	return idx.finish()
}

func (idx *index) testedModule(run, module *hclsyntax.Block) {
	attrs := hcl.Attributes{}
	for _, b := range run.Body.Blocks {
		if b.Type == "variables" {
			for _, a := range b.Body.Attributes {
				if a.Name != "source" && a.Name != "version" {
					attrs[a.Name] = a.AsHCLAttribute()
				}
			}
		}
	}
	for _, name := range []string{"source", "version"} {
		if a := module.Body.Attributes[name]; a != nil {
			attrs[name] = a.AsHCLAttribute()
		}
	}
	name := "run " + strings.Join(run.Labels, " ") // Not an identifier, so no reference can name it.
	idx.call(name, attrs)
	_ = hclsyntax.VisitAll(run.Body, func(n hclsyntax.Node) hcl.Diagnostics {
		if x, ok := n.(*hclsyntax.ScopeTraversalExpr); ok && x.Traversal.RootName() == "output" && len(x.Traversal) > 1 {
			idx.output(name, x.Traversal[1])
		}
		return nil
	})
}
