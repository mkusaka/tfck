package lsp

import (
	"context"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/query"
	"github.com/zclconf/go-cty/cty"
)

type symbol struct {
	name       string
	start, end int
	decl       bool
	expr       hcl.Expression
	typ        cty.Type
	contract   *contract
}
type index struct {
	*document
	symbols      []symbol
	scopes       []*hclsyntax.Block
	declarations map[string]*symbol
}
type snapshot = query.Snapshot[string, any]

const (
	parseKey  = "\x00parse:"
	moduleKey = "\x00module:"
)

// All cached query values are immutable pointers. A NUL namespace keeps
// computed keys disjoint from input filenames on every supported platform.
func newSnapshot() *snapshot {
	return query.New(func(ctx context.Context, k string, read query.Read[string, any]) (any, error) {
		// Every parse query depends only on its own buffer.
		if keys, ok := strings.CutPrefix(k, moduleKey); ok {
			names := strings.Split(keys, "\x00")
			if keys == "" {
				names = nil
			}
			all := &symbols{files: make(map[string]*index, len(names)), names: names}

			for _, name := range names {
				v, err := read(parseKey + name)
				if err != nil {
					return nil, err
				}
				idx := v.(*index)
				all.files[name] = idx

			}
			return all, nil
		}
		if !strings.HasPrefix(k, parseKey) {
			return nil, context.Canceled
		}
		src, err := read(strings.TrimPrefix(k, parseKey))
		if err != nil {
			return nil, err
		}
		return parse(src.(*document)), nil
	}, func(a, b any) bool { return a == b })
}
func parse(d *document) *index {
	idx := &index{document: d}
	f, _ := hclsyntax.ParseConfig([]byte(d.text), "", hcl.InitialPos)
	if f == nil {
		return idx
	}
	body := f.Body.(*hclsyntax.Body)
	for _, b := range body.Blocks {
		if b.Body.Attributes["for_each"] != nil {
			idx.scopes = append(idx.scopes, b)
		}
		var prefix string
		n := 0
		switch b.Type {
		case "locals":
			for _, a := range b.Body.Attributes {
				idx.symbols = append(idx.symbols, symbol{name: "local." + a.Name, start: a.NameRange.Start.Byte, end: a.NameRange.End.Byte, decl: true, expr: a.Expr})
			}
			continue
		case "variable":
			prefix = "var."
		case "module", "output":
			prefix = b.Type + "."
		case "resource", "data", "ephemeral":
			if len(b.Labels) != 2 {
				continue
			}
			n = 1
			if b.Type != "resource" {
				prefix = b.Type + "."
			}
			prefix += b.Labels[0] + "."
		default:
			continue
		}
		if len(b.Labels) != n+1 || !hclsyntax.ValidIdentifier(b.Labels[n]) || !hclsyntax.ValidIdentifier(b.Labels[0]) {
			continue
		}
		label := b.LabelRanges[n]
		a, z := label.Start.Byte, label.End.Byte
		if z-a >= 2 && d.text[a] == '"' {
			a++
			z--
		}
		s := symbol{name: prefix + b.Labels[n], start: a, end: z, decl: true}
		if b.Type == "variable" {
			variable(b, &s)
		}
		if b.Type == "output" && b.Body.Attributes["value"] != nil {
			s.expr = b.Body.Attributes["value"].Expr
		}
		idx.symbols = append(idx.symbols, s)
	}
	hclsyntax.VisitAll(body, func(node hclsyntax.Node) hcl.Diagnostics {
		a, ok := node.(*hclsyntax.Attribute)
		if !ok {
			return nil
		}
		for _, t := range a.Expr.Variables() {
			name := t.RootName()
			n := 1
			switch name {
			case "data", "ephemeral":
				n = 2
			case "each", "count", "self", "path", "terraform":
				continue
			}
			for j := 1; j <= n && j < len(t); j++ {
				attr, ok := t[j].(hcl.TraverseAttr)
				if !ok {
					break
				}
				name += "." + attr.Name
				if j == n {
					end := attr.SrcRange.End.Byte
					idx.symbols = append(idx.symbols, symbol{name: name, start: end - len(attr.Name), end: end})
				}
			}
		}
		return nil
	})
	slices.SortFunc(idx.symbols, func(a, b symbol) int { return a.start - b.start })
	idx.declarations = make(map[string]*symbol)
	for i := range idx.symbols {
		decl := &idx.symbols[i]
		if decl.decl {
			idx.declarations[decl.name] = decl
		}
	}
	return idx
}

type symbols struct {
	files map[string]*index
	names []string
}

// Keep declaration maps on file indexes. An edit to a small document
// should not copy a whole module's declaration table on every keystroke.
func (s *symbols) lookup(name string) (*symbol, bool) {
	for _, file := range slices.Backward(s.names) {
		if decl := s.files[file].declarations[name]; decl != nil {
			return decl, true
		}
	}
	return nil, false
}
func (s *symbols) addresses(yield func(string) bool) {
	for _, file := range s.names {
		for name := range s.files[file].declarations {
			if !yield(name) {
				return
			}
		}
	}
}

type module struct {
	*symbols
	ctx    context.Context
	values map[string]cty.Value
}

func loadModule(ctx context.Context, s *snapshot, names []string) (*module, error) {
	v, err := s.Get(ctx, moduleKey+strings.Join(names, "\x00"))
	if err != nil {
		return nil, err
	}
	return &module{symbols: v.(*symbols), ctx: ctx, values: map[string]cty.Value{}}, nil
}

// Builtin functions are immutable. File reads are disabled in the editor.
var editorFunctions = builtin.Scope("")

func (m *module) value(name string) cty.Value {
	if m.ctx.Err() != nil {
		return cty.DynamicVal
	}
	if v, ok := m.values[name]; ok {
		return v
	}
	m.values[name] = cty.DynamicVal
	s, ok := m.lookup(name)
	if !ok {
		return cty.DynamicVal
	}
	if s.typ != cty.NilType && !s.typ.Equals(cty.DynamicPseudoType) {
		m.values[name] = cty.UnknownVal(s.typ)
	} else if s.expr != nil {
		m.values[name] = m.evaluate(s.expr)
	}
	return m.values[name]
}
func (m *module) evaluate(e hcl.Expression) cty.Value {
	vars := map[string]map[string]cty.Value{"var": {}, "local": {}}
	for _, t := range e.Variables() {
		root := t.RootName()
		if len(t) < 2 || vars[root] == nil {
			continue
		}
		a, ok := t[1].(hcl.TraverseAttr)
		if ok {
			vars[root][a.Name] = m.value(root + "." + a.Name)
		}
	}
	ctx := &hcl.EvalContext{Functions: editorFunctions, Variables: map[string]cty.Value{"var": cty.ObjectVal(vars["var"]), "local": cty.ObjectVal(vars["local"])}}
	v, d := e.Value(ctx)
	if d.HasErrors() || v == cty.NilVal {
		return cty.DynamicVal
	}
	// An unknown collection has no concrete iteration count. Type-check the
	// projection once using the declared element and key types.
	if f, ok := e.(*hclsyntax.ForExpr); ok && !v.IsKnown() && v.Type() == cty.DynamicPseudoType {
		source, ds := f.CollExpr.Value(ctx)
		if ds.HasErrors() || !source.Type().IsCollectionType() {
			return v
		}
		inner := ctx.NewChild()
		inner.Variables = map[string]cty.Value{f.ValVar: cty.UnknownVal(source.Type().ElementType())}
		if f.KeyVar != "" {
			key := cty.String
			if source.Type().IsListType() {
				key = cty.Number
			}
			if source.Type().IsSetType() {
				key = source.Type().ElementType()
			}
			inner.Variables[f.KeyVar] = cty.UnknownVal(key)
		}
		item, ds := f.ValExpr.Value(inner)
		if ds.HasErrors() {
			return v
		}
		elem := item.Type()
		if f.Group {
			elem = cty.List(elem)
		}
		if f.KeyExpr != nil {
			return cty.UnknownVal(cty.Map(elem))
		}
		return cty.UnknownVal(cty.List(elem))
	}
	return v
}
func (m *module) each(idx *index, pos int) cty.Type {
	for _, b := range idx.scopes {
		if pos < b.OpenBraceRange.End.Byte || pos > b.Range().End.Byte {
			continue
		}
		arg := b.Body.Attributes["for_each"]
		if pos >= arg.Range().Start.Byte && pos <= arg.Range().End.Byte {
			continue
		}
		t := m.evaluate(arg.Expr).Type()
		elem := cty.DynamicPseudoType
		switch {
		case t.IsMapType(), t.IsSetType():
			elem = t.ElementType()
		case t.IsObjectType():
			first := true
			for _, v := range t.AttributeTypes() {
				if !first && !v.Equals(elem) {
					elem = cty.DynamicPseudoType
					break
				}
				elem = v
				first = false
			}
		}
		return cty.Object(map[string]cty.Type{"key": cty.String, "value": elem})
	}
	return cty.DynamicPseudoType
}
func (m *module) describe(idx *index, pos int, name string) cty.Type {
	parts := strings.Split(name, ".")
	var t cty.Type
	if parts[0] == "each" {
		t = m.each(idx, pos)
		parts = parts[1:]
	} else if len(parts) >= 2 {
		t = m.value(strings.Join(parts[:2], ".")).Type()
		parts = parts[2:]
	} else {
		return cty.DynamicPseudoType
	}
	for _, p := range parts {
		if t.IsMapType() {
			t = t.ElementType()
		} else if t.IsObjectType() && t.HasAttribute(p) {
			t = t.AttributeType(p)
		} else {
			return cty.DynamicPseudoType
		}
	}
	return t
}
func separator(r rune) bool {
	return !(unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || r == '-' || r == '_' || r == '.')
}
func (m *module) completion(idx *index, pos int) any {
	prefix := idx.text[len(strings.TrimRightFunc(idx.text[:pos], func(c rune) bool { return !separator(c) })):pos]
	root, partial, ok := strings.Cut(prefix, ".")
	candidates := map[string]bool{}
	if !ok {
		partial = prefix
		for k := range builtin.Functions("") {
			candidates[k] = true
		}
		for k := range m.addresses {
			r, _, _ := strings.Cut(k, ".")
			candidates[r] = true
		}
		if m.each(idx, pos).IsObjectType() {
			candidates["each"] = true
		}
	} else {
		i := strings.LastIndexByte(prefix, '.')
		root, partial = prefix[:i], prefix[i+1:]
		for k := range m.addresses {
			if tail, ok := strings.CutPrefix(k, root+"."); ok {
				part, _, _ := strings.Cut(tail, ".")
				candidates[part] = true
			}
		}
		t := m.describe(idx, pos, root)
		if t.IsObjectType() {
			for n := range t.AttributeTypes() {
				if !hclsyntax.ValidIdentifier(n) {
					continue
				}
				candidates[n] = true
			}
		}
	}
	result := []object{}
	for _, name := range slices.Sorted(maps.Keys(candidates)) {
		if strings.HasPrefix(name, partial) {
			item := object{"label": name}
			if ok {
				if detail := m.metadata(root + "." + name); detail != "" {
					item["detail"] = detail
				}
			}
			result = append(result, item)
		}
	}
	return result
}
