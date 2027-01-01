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
	attrs      hcl.Attributes
}
type index struct {
	*document
	symbols      []symbol
	calls        []moduleCall
	outputs      []outputRef
	paths        []pathRef
	state        []extentRange // moved and removed blocks, which name old addresses.
	counts       []eachScope
	scopes       []eachScope
	input        bool
	override     bool
	declarations map[string]*symbol
	escaped      []extentRange // JSON strings with escapes, without quotes.
	unlocated    bool          // Some reference has no place in the source.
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
				if idx.override {
					all.overrides = append(all.overrides, idx)
				}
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
		return parse(strings.TrimPrefix(k, parseKey), src.(*document)), nil
	}, func(a, b any) bool { return a == b })
}
func (idx *index) references(e hcl.Expression) {
	for _, t := range e.Variables() {
		idx.reference(t)
	}
}

// staticReferences finds the addresses that JSON writes as plain text.
func (idx *index) staticReferences(name string, e hcl.Expression) {
	switch name {
	case "depends_on", "replace_triggered_by", "lifecycle", "from", "to":
	default:
		return
	}
	if items, ds := hcl.ExprList(e); !ds.HasErrors() {
		for _, item := range items {
			idx.staticReferences(name, item)
		}
	} else if pairs, ds := hcl.ExprMap(e); !ds.HasErrors() {
		for _, pair := range pairs {
			if key, _ := pair.Key.Value(nil); key.Type() == cty.String && key.IsKnown() && !key.IsNull() {
				idx.staticReferences(key.AsString(), pair.Value)
			}
		}
	} else if t, ok := absTraversal(e); ok {
		idx.reference(t)
	}
}

// absTraversal is hcl.AbsTraversalForExpr with the right ranges for JSON,
// where the library does not count the quote before the text.
func absTraversal(e hcl.Expression) (hcl.Traversal, bool) {
	t, ds := hcl.AbsTraversalForExpr(e)
	if ds.HasErrors() || !strings.HasSuffix(e.Range().Filename, ".json") {
		return t, !ds.HasErrors()
	}
	moved := func(r hcl.Range) hcl.Range {
		r.Start.Byte++
		r.End.Byte++
		return r
	}
	t = slices.Clone(t)
	for i, step := range t {
		switch step := step.(type) {
		case hcl.TraverseRoot:
			step.SrcRange = moved(step.SrcRange)
			t[i] = step
		case hcl.TraverseAttr:
			step.SrcRange = moved(step.SrcRange)
			t[i] = step
		}
	}
	return t, true
}

func (idx *index) reference(t hcl.Traversal) {
	if t.RootName() == "resource" && len(t) > 2 {
		t = append(hcl.Traversal{hcl.TraverseRoot{Name: traversalName(t[1])}}, t[2:]...)
	}
	idx.outputReference(t)
	name := t.RootName()
	n := 1
	switch name {
	case "data", "ephemeral", "action":
		n = 2
	case "each", "count", "self", "path", "terraform":
		return
	}
	for j := 1; j <= n && j < len(t); j++ {
		attr, ok := t[j].(hcl.TraverseAttr)
		if !ok {
			break
		}
		name += "." + attr.Name
		if j == n {
			end := idx.rawOffset(attr.SrcRange.End.Byte)
			start := end - len(attr.Name)
			if start >= 0 && end <= len(idx.text) && idx.text[start:end] == attr.Name {
				idx.symbols = append(idx.symbols, symbol{name: name, start: start, end: end})
			} else {
				idx.unlocated = true
			}
		}
	}
}
func (idx *index) finish() *index {
	slices.SortFunc(idx.symbols, func(a, b symbol) int { return a.start - b.start })
	// Blocks in JSON can share a label.
	idx.symbols = slices.CompactFunc(idx.symbols, func(a, b symbol) bool { return a.name == b.name && a.start == b.start && a.decl && b.decl })
	slices.SortStableFunc(idx.outputs, func(a, b outputRef) int { return a.at.start - b.at.start })
	for _, call := range idx.calls {
		slices.SortFunc(call.arguments, func(a, b symbol) int { return a.start - b.start })
	}
	idx.declarations = make(map[string]*symbol)
	for i := range idx.symbols {
		decl := &idx.symbols[i]
		if decl.decl {
			if prev := idx.declarations[decl.name]; idx.override && prev != nil && decl.attrs != nil {
				merged := *decl
				merged.attrs = maps.Clone(prev.attrs)
				maps.Copy(merged.attrs, decl.attrs)
				decl = &merged
			}
			idx.declarations[decl.name] = decl
		}
	}
	return idx
}

type symbols struct {
	files     map[string]*index
	names     []string
	overrides []*index
}

// Keep declaration maps on file indexes. An edit to a small document
// should not copy a whole module's declaration table on every keystroke.
func (s *symbols) lookup(name string) (*symbol, bool) {
	for _, file := range slices.Backward(s.names) {
		idx := s.files[file]
		if decl := idx.declarations[name]; !idx.override && decl != nil {
			if len(s.overrides) == 0 {
				return decl, true
			}
			effective := *decl
			var attrs hcl.Attributes
			for _, over := range s.overrides {
				if update := over.declarations[name]; update != nil {
					if strings.HasPrefix(name, "local.") {
						effective = *update
					} else {
						if attrs == nil {
							attrs = make(hcl.Attributes)
							maps.Copy(attrs, decl.attrs)
						}
						maps.Copy(attrs, update.attrs)
					}
				}
			}
			if attrs != nil {
				effective.attrs = attrs
				effective.contractFromAttrs()
			}
			return &effective, true
		}
	}
	return nil, false
}
func (s *symbols) addresses(yield func(string) bool) {
	for _, file := range s.names {
		if s.files[file].override {
			continue
		}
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
	if s.contract != nil {
		m.values[name] = m.values[name].WithMarks(s.contract.marks)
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
		if ds.HasErrors() || source.ContainsMarked() || !source.Type().IsCollectionType() {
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
		elem := visibleType(item)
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
func visibleType(v cty.Value) cty.Type {
	if v.ContainsMarked() {
		return cty.DynamicPseudoType
	}
	return v.Type()
}

func (m *module) each(idx *index, pos int) cty.Type {
	for _, b := range idx.scopes {
		if pos < b.start || pos > b.end {
			continue
		}
		arg := b.arg
		if pos >= arg.Range.Start.Byte && pos <= arg.Range.End.Byte {
			continue
		}
		if len(m.overrides) != 0 && b.address != "" {
			if effective, ok := m.lookup(b.address); ok {
				arg = effective.attrs["for_each"]
			}
			if arg == nil {
				continue
			}
		}
		t := visibleType(m.evaluate(arg.Expr))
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
		t = visibleType(m.value(strings.Join(parts[:2], ".")))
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
	if idx.input {
		root, partial, ok = "var", prefix, true
		for k := range m.addresses {
			if name, found := strings.CutPrefix(k, "var."); found {
				candidates[name] = true
			}
		}
	} else if !ok {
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
