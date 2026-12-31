package analysis

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

// An unknown argument often has few possible values: the arms of a
// conditional, the entries of a map indexed by an input, or an input's
// default. A reach collects those that are written down, and the inputs whose
// validations describe the rest. Everything else is skipped, so the result is
// incomplete but each entry can really arrive.
type reach struct {
	literals []validationWitness
	inputs   []inputReach
	steps    int
	// gates are inputs that decide whether the argument exists at all. A
	// choice made by the same input may never be used.
	gates map[string]bool
}

type inputReach struct {
	m     *module
	path  string // var.name or var.name.field
	chain []inputReach
}

// anyElement selects every element of a collection.
const anyElement = "*"

func (r *reach) walk(m *module, e hcl.Expression, field []string, chain []inputReach) {
	if r.steps--; r.steps < 0 || m.ctx.Err() != nil {
		return
	}
	switch x := e.(type) {
	case *hclsyntax.ParenthesesExpr:
		r.walk(m, x.Expression, field, chain)
	case *hclsyntax.LiteralValueExpr, *hclsyntax.TemplateExpr, *hclsyntax.UnaryOpExpr:
		if len(field) > 0 || len(e.Variables()) > 0 || len(chain) > 0 {
			return // A validation on the way may exclude the value.
		}
		if v, ds := e.Value(nil); !ds.HasErrors() && v.IsWhollyKnown() && !v.IsNull() && v.Type().IsPrimitiveType() {
			r.literals = append(r.literals, validationWitness{v, e.Range()})
		}
	case *hclsyntax.ConditionalExpr:
		r.conditional(m, x, field, chain)
	case *hclsyntax.ObjectConsExpr:
		if len(field) == 0 {
			return
		}
		for _, item := range x.Items {
			key, ds := item.KeyExpr.Value(nil)
			if field[0] == anyElement || !ds.HasErrors() && key.RawEquals(cty.StringVal(field[0])) {
				r.walk(m, item.ValueExpr, field[1:], chain)
			}
		}
	case *hclsyntax.TupleConsExpr:
		if len(field) > 0 && field[0] == anyElement {
			for _, item := range x.Exprs {
				r.walk(m, item, field[1:], chain)
			}
		}
	case *hclsyntax.IndexExpr:
		if key, ok := r.key(m, x.Key); ok {
			r.walk(m, x.Collection, append([]string{key}, field...), chain)
		}
	case *hclsyntax.RelativeTraversalExpr:
		if steps, ok := traversalSteps(x.Traversal); ok {
			r.walk(m, x.Source, append(steps, field...), chain)
		}
	case *hclsyntax.FunctionCallExpr:
		if x.ExpandFinal {
			return
		}
		switch strings.TrimPrefix(x.Name, "core::") {
		case "lookup":
			if len(x.Args) < 2 {
				return
			}
			if key, ok := r.key(m, x.Args[1]); ok {
				r.walk(m, x.Args[0], append([]string{key}, field...), chain)
				if len(x.Args) == 3 && key == anyElement {
					r.walk(m, x.Args[2], field, chain)
				}
			}
		case "coalesce":
			for _, arg := range x.Args {
				r.walk(m, arg, field, chain)
			}
		}
	case *hclsyntax.ScopeTraversalExpr:
		r.reference(m, x.Traversal, field, chain)
	}
}

// key names the element that an index selects, or anyElement.
func (r *reach) key(m *module, e hcl.Expression) (string, bool) {
	if v := m.valueOutside(e); v.IsKnown() && !v.IsMarked() && !v.IsNull() && v.Type() == cty.String {
		return v.AsString(), true
	}
	return anyElement, !r.gated(m.inputsOf(e))
}

// valueOutside evaluates an expression that may stand in another scope. Names
// from that scope, such as iterators, make it unknown.
func (m *module) valueOutside(e hcl.Expression) cty.Value {
	for _, tr := range m.syntaxOf(e).variables {
		if root := tr.RootName(); root != "path" && root != "terraform" && m.items[referenceKey(tr)] == nil {
			return cty.DynamicVal
		}
	}
	return m.valueForMarks(e, nil)
}

func traversalSteps(tr hcl.Traversal) (steps []string, ok bool) {
	for _, step := range tr {
		switch s := step.(type) {
		case hcl.TraverseAttr:
			steps = append(steps, s.Name)
		case hcl.TraverseIndex:
			if s.Key.Type() != cty.String {
				return nil, false
			}
			steps = append(steps, s.Key.AsString())
		default:
			return nil, false
		}
	}
	return steps, true
}

func (r *reach) reference(m *module, tr hcl.Traversal, field []string, chain []inputReach) {
	d := m.items[referenceKey(tr)]
	if d == nil {
		return
	}
	steps, ok := traversalSteps(tr[2:])
	if !ok {
		return
	}
	field = append(steps, field...)
	switch tr.RootName() {
	case "local":
		if d.expr != nil {
			r.walk(m, d.expr, field, chain)
		}
	case "var":
		if d.block == nil || !d.done || d.invalid || d.val.ContainsMarked() || slices.Contains(field, anyElement) {
			return
		}
		here := inputReach{m: m, path: strings.Join(append([]string{referenceKey(tr)}, field...), ".")}
		in, set := m.inputs[d.block.Labels[0]]
		if m.parent != nil && set {
			if in.expr == nil {
				return
			}
			if len(m.blocksOf(d.block.Body, "validation")) > 0 {
				chain = append(slices.Clone(chain), here)
			}
			r.walk(m.parent, in.expr, field, chain)
			return
		}
		if set || m.parent != nil {
			return // A known value is checked where it is used.
		}
		here.chain = chain
		r.inputs = append(r.inputs, here)
		if def := m.attributesOf(d.block.Body)["default"]; def != nil {
			r.walk(m, def.Expr, field, chain)
		}
	}
}

func (r *reach) conditional(m *module, x *hclsyntax.ConditionalExpr, field []string, chain []inputReach) {
	if v, _ := m.valueOutside(x.Condition).Unmark(); v.IsKnown() && !v.IsNull() && v.Type() == cty.Bool {
		arm := x.FalseResult
		if v.True() {
			arm = x.TrueResult
		}
		r.walk(m, arm, field, chain)
		return
	}
	deciding := m.inputsOf(x.Condition)
	if r.gated(deciding) {
		return
	}
	// An input that the condition inspects is restricted in the arms, except
	// by a test for null.
	inputs, literals := len(r.inputs), len(r.literals)
	for _, arm := range []hclsyntax.Expression{x.TrueResult, x.FalseResult} {
		r.walk(m, arm, field, chain)
	}
	if nullTest(x.Condition) {
		return
	}
	kept := r.inputs[:inputs]
	dropped := false
	for _, in := range r.inputs[inputs:] {
		root := strings.Join(strings.SplitN(in.path, ".", 3)[:2], ".")
		if deciding[in.m.prefix+root] {
			dropped = true
		} else {
			kept = append(kept, in)
		}
	}
	r.inputs = kept
	if dropped {
		r.literals = r.literals[:literals]
	}
}

func nullTest(e hcl.Expression) bool {
	x, ok := unparen(e).(*hclsyntax.BinaryOpExpr)
	if !ok || x.Op != hclsyntax.OpEqual && x.Op != hclsyntax.OpNotEqual {
		return false
	}
	isNull := func(e hclsyntax.Expression) bool {
		l, ok := unparen(e).(*hclsyntax.LiteralValueExpr)
		return ok && l.Val.IsNull()
	}
	return isNull(x.LHS) || isNull(x.RHS)
}

func (r *reach) gated(inputs map[string]bool) bool {
	for name := range inputs {
		if r.gates[name] {
			return true
		}
	}
	return false
}

// inputsOf lists the inputs that an expression depends on, through locals and
// module arguments. Names carry their module's prefix.
func (m *module) inputsOf(e hcl.Expression) map[string]bool {
	out := map[string]bool{}
	var visit func(*module, hcl.Expression)
	visit = func(m *module, e hcl.Expression) {
		for _, tr := range m.syntaxOf(e).variables {
			key := referenceKey(tr)
			if key == "" || out[m.prefix+key] {
				continue
			}
			out[m.prefix+key] = true
			d := m.items[key]
			switch {
			case d == nil:
			case d.expr != nil:
				visit(m, d.expr)
			case d.block != nil && d.block.Type == "variable" && m.parent != nil:
				if in := m.inputs[d.block.Labels[0]]; in.expr != nil {
					visit(m.parent, in.expr)
				}
			}
		}
	}
	visit(m, e)
	return out
}

// expansionInputs lists the inputs that decide whether the current
// declaration, or a module call around it, has instances.
func (m *module) expansionInputs(blocks []hcl.Expression) map[string]bool {
	out := map[string]bool{}
	add := func(m *module, e hcl.Expression) {
		for name := range m.inputsOf(e) {
			out[name] = true
		}
	}
	for _, e := range blocks {
		add(m, e)
	}
	d := m.current
	for p := m; p != nil && d != nil && d.block != nil; p, d = p.parent, p.caller {
		attrs := p.attributesOf(d.block.Body)
		for _, name := range []string{"count", "for_each"} {
			if a := attrs[name]; a != nil {
				add(p, a.Expr)
			}
		}
	}
	return out
}

// checkReachable compares the values that can arrive at the arguments of one
// block with the limits that the provider states for them.
func (m *module) checkReachable(resource, path string, attrs hcl.Attributes, scope bindings, blocks []hcl.Expression, vals bindings, nested provider.NestedBlocks, baseline []provider.Diagnostic) {
	if m.Concrete || m.assume != nil || m.validating || m.ctx.Err() != nil {
		return
	}
	if _, shadowed := scope["var"]; shadowed {
		return
	}
	if _, shadowed := scope["local"]; shadowed {
		return
	}
	live := path == "" && m.Provider.HasRPC(resource)
	var gates map[string]bool
	for _, name := range sorted(attrs) {
		a := attrs[name]
		rules := m.Provider.Limits(resource, path+name)
		if len(rules) == 0 && !live || len(m.syntaxOf(a.Expr).variables) == 0 {
			continue
		}
		if v := m.valueForMarks(a.Expr, scope); v.IsKnown() || v.ContainsMarked() {
			continue
		}
		if gates == nil {
			gates = m.expansionInputs(blocks)
		}
		r := reach{steps: 256, gates: gates}
		r.walk(m, a.Expr, nil, nil)
		want := m.Provider.FieldType(resource, path+name)
		for _, w := range r.literals {
			m.reportReachable(w, want, rules, live, resource, path+name, vals, nested, baseline, a.Expr.Range())
		}
		if m.parent == nil && attrPath(a.Expr) != "" && strings.Count(attrPath(a.Expr), ".") == 1 && strings.HasPrefix(attrPath(a.Expr), "var.") && path == "" {
			continue // checkValidation covers a directly assigned input.
		}
		for _, in := range r.inputs {
			if domain := in.domain(want); domain.path != "" && domain.lower <= domain.upper && len(rules) > 0 {
				m.compareDomain(domain, rules, resource, path+name, vals, nested, baseline, live, a.Expr.Range())
			}
		}
	}
}

// domain intersects the validations of an input with those of the module
// inputs that it passes through.
func (in inputReach) domain(want cty.Type) scalarDomain {
	if want != cty.Number && want != cty.String {
		return scalarDomain{}
	}
	domain := newDomain(in.path)
	for _, step := range append(slices.Clone(in.chain), in) {
		root := strings.Join(strings.SplitN(step.path, ".", 3)[:2], ".")
		d := step.m.items[root]
		if d.optional == cty.NilType || fieldType(d.optional.WithoutOptionalAttributesDeep(), strings.Split(step.path, ".")[2:]) != want {
			return scalarDomain{}
		}
		domain.path = step.path
		for _, b := range step.m.blocksOf(d.block.Body, "validation") {
			cond := step.m.attributesOf(b.Body)["condition"]
			if cond == nil {
				return scalarDomain{}
			}
			if !readsValue(cond.Expr, step.path) {
				continue // It does not restrict this value.
			}
			if !domain.intersect(cond.Expr, want) {
				return scalarDomain{}
			}
		}
	}
	return domain
}

// readsValue reports whether an expression reads a value, all of an object
// around it or a part of it.
func readsValue(e hcl.Expression, path string) bool {
	parts := strings.Split(path, ".")
	for _, tr := range e.Variables() {
		same := tr.RootName() == parts[0]
		for i, step := range tr[1:] {
			a, ok := step.(hcl.TraverseAttr)
			if !ok || i+1 >= len(parts) {
				break
			}
			same = same && a.Name == parts[i+1]
		}
		if same {
			return true
		}
	}
	return false
}

func fieldType(t cty.Type, field []string) cty.Type {
	for _, name := range field {
		switch {
		case t.IsObjectType() && t.HasAttribute(name):
			t = t.AttributeType(name)
		case t.IsMapType():
			t = t.ElementType()
		default:
			return cty.NilType
		}
	}
	return t
}

func (m *module) reportReachable(w validationWitness, want cty.Type, rules []provider.Constraint, live bool, resource, name string, vals bindings, nested provider.NestedBlocks, baseline []provider.Diagnostic, use hcl.Range) {
	value, err := convert.Convert(w.value, want)
	if err != nil || !value.Type().IsPrimitiveType() || value.Type() == cty.Bool {
		return
	}
	key := probeKey{"reach " + resource, name, provider.Display(value), w.at}
	if m.probed[key] {
		return
	}
	if m.probed == nil {
		m.probed = map[probeKey]bool{}
	}
	m.probed[key] = true
	details := provider.Details{}
	rejected := false
	for _, rule := range rules {
		if !rule.Permits(value) {
			details, rejected = provider.Details{Expected: rule.Expectation(name), Actual: provider.Display(value)}, true
		}
	}
	if !rejected && live {
		details, rejected = m.Provider.Probe(m.ctx, resource, name, vals, nested, baseline, value)
	}
	if rejected {
		m.possible++
		m.addDetails(details, "TFCK_VALUE", "warning", "This value can reach "+name+", which does not accept it", w.at, use)
		m.possible--
	}
}
