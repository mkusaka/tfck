package lsp

import (
	"context"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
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
}
type index struct {
	*document
	symbols []symbol
	scopes  []*hclsyntax.Block
}
type snapshot = query.Snapshot[string, any]

func newSnapshot() *snapshot {
	return query.New(func(ctx context.Context, k string, read query.Read[string, any]) (any, error) {
		// Every parse query depends only on its own buffer.
		if !strings.HasPrefix(k, "\x00parse:") {
			return nil, context.Canceled
		}
		src, err := read(strings.TrimPrefix(k, "\x00parse:"))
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
				idx.symbols = append(idx.symbols, symbol{"local." + a.Name, a.NameRange.Start.Byte, a.NameRange.End.Byte, true, a.Expr, cty.NilType})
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
		if len(b.Labels) != n+1 {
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
			if t := b.Body.Attributes["type"]; t != nil {
				if typ, _, diags := typeexpr.TypeConstraintWithDefaults(t.Expr); !diags.HasErrors() {
					s.typ = typ.WithoutOptionalAttributesDeep()
				}
			}
			if val := b.Body.Attributes["default"]; val != nil {
				s.expr = val.Expr
			}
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
	return idx
}

type module struct {
	ctx          context.Context
	files        map[string]*index
	names        []string
	declarations map[string]symbol
	values       map[string]cty.Value
}

func loadModule(ctx context.Context, s *snapshot, names []string) (*module, error) {
	m := &module{ctx: ctx, files: map[string]*index{}, names: names, declarations: map[string]symbol{}, values: map[string]cty.Value{}}
	for _, name := range names {
		p, e := s.Get(ctx, "\x00parse:"+name)
		if e != nil {
			return nil, e
		}
		idx := p.(*index)
		m.files[name] = idx
		for _, s := range idx.symbols {
			if s.decl {
				m.declarations[s.name] = s
			}
		}
	}
	return m, nil
}
func (m *module) value(name string) cty.Value {
	if m.ctx.Err() != nil {
		return cty.DynamicVal
	}
	if v, ok := m.values[name]; ok {
		return v
	}
	m.values[name] = cty.DynamicVal
	s, ok := m.declarations[name]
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
	ctx := &hcl.EvalContext{Functions: builtin.Functions(""), Variables: map[string]cty.Value{"var": cty.ObjectVal(vars["var"]), "local": cty.ObjectVal(vars["local"])}}
	v, d := e.Value(ctx)
	if d.HasErrors() || v == cty.NilVal {
		return cty.DynamicVal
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
		for k := range m.declarations {
			r, _, _ := strings.Cut(k, ".")
			candidates[r] = true
		}
		if m.each(idx, pos).IsObjectType() {
			candidates["each"] = true
		}
	} else {
		i := strings.LastIndexByte(prefix, '.')
		root, partial = prefix[:i], prefix[i+1:]
		for k := range m.declarations {
			if tail, ok := strings.CutPrefix(k, root+"."); ok {
				part, _, _ := strings.Cut(tail, ".")
				candidates[part] = true
			}
		}
		t := m.describe(idx, pos, root)
		if t.IsObjectType() {
			for n := range t.AttributeTypes() {
				candidates[n] = true
			}
		}
	}
	result := []object{}
	for _, name := range slices.Sorted(maps.Keys(candidates)) {
		if strings.HasPrefix(name, partial) {
			result = append(result, object{"label": name})
		}
	}
	return result
}
