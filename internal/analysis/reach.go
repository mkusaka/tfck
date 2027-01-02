package analysis

import (
	"maps"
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
	literals []literalReach
	inputs   []inputReach
	nulls    []nullReach // Where null is written or an optional attribute is read.
	// attributes are configured arguments of other resources.
	attributes []attributeReach
	steps      int
	// owners gives each module's declaration on the way, whose for_each
	// defines each.value there.
	owners map[*module]*decl
	// gates are inputs that decide whether the argument exists at all. A
	// choice made by the same input may never be used.
	gates map[string]bool
	// tested are inputs and locals in the conditions around the current arm.
	tested map[string]bool
	// when holds the conditions for the current arm, and for the use. Whether
	// they contradict each other is asked only before a finding.
	when []pathCondition
}

type literalReach struct {
	validationWitness
	when []pathCondition
}

type nullReach struct {
	at   hcl.Range
	when []pathCondition
}

type attributeReach struct {
	resource, path, address string
	at                      hcl.Range
	when                    []pathCondition
}

type inputReach struct {
	m     *module
	path  string // var.name or var.name.field
	chain []inputReach
	when  []pathCondition
}

// anyElement selects every element of a collection. No key contains it.
const anyElement = "\x00"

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
		if x, ok := e.(*hclsyntax.LiteralValueExpr); ok && x.Val.IsNull() {
			r.nulls = append(r.nulls, nullReach{e.Range(), r.when})
			return
		}
		if v, ds := e.Value(nil); !ds.HasErrors() && v.IsWhollyKnown() && !v.IsNull() && v.Type().IsPrimitiveType() {
			r.literals = append(r.literals, literalReach{validationWitness{v, e.Range()}, r.when})
		}
	case *hclsyntax.ConditionalExpr:
		r.conditional(m, x, field, chain)
	case *hclsyntax.ObjectConsExpr:
		if len(field) == 0 {
			r.compound(e, cty.EmptyObjectVal, chain)
			return
		}
		for _, item := range slices.Backward(x.Items) {
			key, ds := item.KeyExpr.Value(nil)
			found := !ds.HasErrors() && key.RawEquals(cty.StringVal(field[0]))
			if field[0] == anyElement || found {
				r.walk(m, item.ValueExpr, field[1:], chain)
			}
			if found {
				break // The last of equal keys wins.
			}
		}
	case *hclsyntax.TupleConsExpr:
		if len(field) == 0 {
			r.compound(e, cty.EmptyTupleVal, chain)
		}
		if len(field) > 0 && field[0] == anyElement {
			for _, item := range x.Exprs {
				r.walk(m, item, field[1:], chain)
			}
		}
	case *hclsyntax.IndexExpr:
		if key, ok := r.key(m, x.Key); ok {
			nulls := len(r.nulls)
			r.walk(m, x.Collection, append([]string{key}, field...), chain)
			if key == anyElement {
				r.nulls = r.nulls[:nulls] // The key usually selects a set entry.
			}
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
				if len(x.Args) == 3 && (key == anyElement || !m.valueOutside(x.Args[0]).IsKnown() && !r.gated(m.inputsOf(x.Args[0]))) {
					r.walk(m, x.Args[2], field, chain)
				}
			}
		case "try":
			// A fallback counts as long as all arguments before it may fail.
			for i, arg := range x.Args {
				if i > 0 {
					r.walk(m, arg, field, chain)
				}
				if m.fact(arg, nil).Safe || !readsOnlyInputs(arg) {
					break
				}
			}
		case "coalesce":
			nulls := len(r.nulls)
			for _, arg := range x.Args {
				r.walk(m, arg, field, chain)
			}
			r.nulls = r.nulls[:nulls]
		}
	case *hclsyntax.ScopeTraversalExpr:
		r.reference(m, x.Traversal, field, chain)
	}
}

// compound notes a written object or tuple, whose kind alone can be wrong.
func (r *reach) compound(e hcl.Expression, kind cty.Value, chain []inputReach) {
	if len(chain) == 0 {
		r.literals = append(r.literals, literalReach{validationWitness{kind, e.Range()}, r.when})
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
	if tr.RootName() == "each" {
		r.eachValue(m, tr, field)
		return
	}
	d := m.items[referenceKey(tr)]
	if d == nil {
		return
	}
	if d.block != nil && (d.block.Type == "resource" || d.block.Type == "data") {
		r.attribute(m, d, tr, field, chain)
		return
	}
	steps, ok := traversalSteps(tr[2:])
	if !ok {
		return
	}
	field = append(steps, field...)
	if key := m.prefix + referenceKey(tr); r.gates[key] || r.tested[key] {
		// The value also decides whether the argument exists or which arm
		// applies, most often by a test for null. A default such as -1 then
		// often stands for no instance.
		nulls, literals := len(r.nulls), len(r.literals)
		defer func() {
			r.nulls = r.nulls[:min(nulls, len(r.nulls))]
			if r.gates[key] {
				r.literals = r.literals[:min(literals, len(r.literals))]
			}
		}()
	}
	switch tr.RootName() {
	case "local":
		if d.expr != nil {
			r.walk(m, d.expr, field, chain)
		}
	case "var":
		if d.block == nil || !d.done || d.invalid || d.val.ContainsMarked() {
			return
		}
		if omittable(d, field) {
			r.nulls = append(r.nulls, nullReach{tr.SourceRange(), r.when})
		}
		if slices.Contains(field, anyElement) {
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
			if r.owners == nil {
				r.owners = map[*module]*decl{}
			}
			r.owners[m.parent] = m.caller
			nulls := len(r.nulls)
			r.walk(m.parent, in.expr, field, chain)
			if len(field) == 0 && d.nonNull {
				r.nulls = r.nulls[:nulls] // The input's default replaces null.
			}
			return
		}
		if set || m.parent != nil {
			return // A known value is checked where it is used.
		}
		here.chain, here.when = chain, r.when
		r.inputs = append(r.inputs, here)
		if def := m.attributesOf(d.block.Body)["default"]; def != nil {
			nulls := len(r.nulls)
			r.walk(m, def.Expr, field, chain)
			r.nulls = r.nulls[:nulls] // The case of omitted inputs covers these.
		}
	}
}

// attribute notes a reference to an argument that the other resource sets. One
// that it leaves out is up to the provider.
func (r *reach) attribute(m *module, d *decl, tr hcl.Traversal, field []string, chain []inputReach) {
	if len(chain) > 0 {
		return
	}
	attrs := m.attributesOf(d.block.Body)
	steps := tr[strings.Count(referenceKey(tr), ".")+1:]
	if attrs["count"] != nil || attrs["for_each"] != nil {
		if len(steps) > 0 {
			steps = steps[1:]
		} else if len(field) > 0 {
			field = field[1:]
		}
	}
	names, ok := traversalSteps(steps)
	if field = append(names, field...); !ok || len(field) != 1 {
		return
	}
	resource := m.resourceSchema(d.block, attrs)
	if attrs[field[0]] == nil && (field[0] != "id" || !m.Provider.HasAttribute(resource, "id")) {
		return
	}
	r.attributes = append(r.attributes, attributeReach{resource, field[0], referenceKey(tr), tr.SourceRange(), r.when})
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
	if answer, settled := m.settled(x.Condition); settled {
		arm := x.FalseResult
		if answer {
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
	inputs, literals, nulls, attributes := len(r.inputs), len(r.literals), len(r.nulls), len(r.attributes)
	outer := r.tested
	r.tested = maps.Clone(deciding)
	maps.Copy(r.tested, outer)
	when := slices.Clip(r.when)
	for _, arm := range []hclsyntax.Expression{x.TrueResult, x.FalseResult} {
		r.when = append(when, pathCondition{m: m, owner: r.owners[m], e: x.Condition, want: arm == x.TrueResult})
		r.walk(m, arm, field, chain)
	}
	r.when = when
	r.tested = outer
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
		r.literals, r.nulls, r.attributes = r.literals[:literals], r.nulls[:nulls], r.attributes[:attributes]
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
		if p == m && m.expanding {
			continue // This is the expression that decides.
		}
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
		want := m.Provider.FieldType(resource, path+name)
		if len(rules) == 0 && !live && want == cty.DynamicPseudoType || len(m.syntaxOf(a.Expr).variables) == 0 {
			continue
		}
		if list, ok := unparen(a.Expr).(*hclsyntax.TupleConsExpr); ok && strings.HasSuffix(name, "_ids") {
			for _, e := range list.Exprs {
				r := reach{steps: 64}
				r.walk(m, e, nil, nil)
				for _, from := range r.attributes {
					m.reportAttribute(from, nil, resource, path+name, e.Range())
				}
			}
		}
		if v := m.valueForMarks(a.Expr, scope); v.IsKnown() || v.ContainsMarked() {
			continue
		}
		if gates == nil {
			gates = m.expansionInputs(blocks)
		}
		r := reach{steps: 256, gates: gates, when: m.existence(blocks)}
		r.walk(m, a.Expr, nil, nil)
		for _, from := range r.attributes {
			m.reportAttribute(from, rules, resource, path+name, a.Expr.Range())
		}
		for _, w := range r.literals {
			m.reportReachable(w, want, rules, live, resource, path+name, vals, nested, baseline, a.Expr.Range())
		}
		if m.parent == nil && attrPath(a.Expr) != "" && strings.Count(attrPath(a.Expr), ".") == 1 && strings.HasPrefix(attrPath(a.Expr), "var.") && path == "" {
			continue // checkValidation covers a directly assigned input.
		}
		for _, in := range r.inputs {
			if domain := in.domain(want); domain.path != "" && domain.lower <= domain.upper && len(rules) > 0 && !impossible(in.when) {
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

// reportAttribute compares what two arguments permit: the one whose value
// arrives and the one that receives it, as in role_arn = aws_iam_role.a.name.
func (m *module) reportAttribute(from attributeReach, rules []provider.Constraint, resource, name string, use hcl.Range) {
	limits := m.Provider.Limits(from.resource, from.path)
	if from.path == "id" {
		limits = m.Provider.ID(from.resource)
	}
	has, wants, ok := provider.Excludes(limits, rules)
	kind := ""
	if !ok && from.path == "id" && !slices.ContainsFunc(rules, func(c provider.Constraint) bool { return c.Kind == "regex" || c.Kind == "format" }) {
		kind = m.Provider.OtherKind(resource, name, from.resource) // Nothing but the name tells.
	}
	key := probeKey{"reach " + resource, name, from.address + "." + from.path, from.at}
	if !ok && kind == "" || m.probed[key] || impossible(from.when) {
		return
	}
	if m.probed == nil {
		m.probed = map[probeKey]bool{}
	}
	m.probed[key] = true
	if kind != "" {
		m.possible++
		m.addDetails(provider.Details{Expected: "the ID of " + kind, Actual: from.address + ".id"}, "TFCK_VALUE", "warning", from.address+".id is the ID of another kind of resource than "+name+" is named after", from.at, use)
		m.possible--
		return
	}
	details := provider.Details{Expected: wants.Expectation(name), Actual: has.Expectation(from.path)}
	if other := strings.ToLower(wants.Pattern); wants.Kind == "format" && m.Provider.HasAttribute(from.resource, other) {
		details.Expected += ", such as " + from.address + "." + other
	} else if wants.Kind == "regex" && from.path != "id" && strings.HasSuffix(name, "_id") && m.Provider.HasAttribute(from.resource, "id") {
		details.Expected += ", such as " + from.address + ".id"
	}
	m.possible++
	m.addDetails(details, "TFCK_VALUE", "warning", from.address+"."+from.path+" cannot be a value that "+name+" accepts", from.at, use)
	m.possible--
}

func (m *module) reportReachable(w literalReach, want cty.Type, rules []provider.Constraint, live bool, resource, name string, vals bindings, nested provider.NestedBlocks, baseline []provider.Diagnostic, use hcl.Range) {
	value, err := convert.Convert(w.value, want)
	// The entries of a written object or tuple are not known here.
	mismatch := err != nil && (w.value.Type().IsPrimitiveType() || want.IsPrimitiveType())
	if !mismatch && (err != nil || !value.Type().IsPrimitiveType() || value.Type() == cty.Bool) {
		return
	}
	key := probeKey{"reach " + resource, name, provider.Display(w.value), w.at}
	if m.probed[key] {
		return
	}
	if m.probed == nil {
		m.probed = map[probeKey]bool{}
	}
	m.probed[key] = true
	details := provider.Details{}
	rejected := false
	if mismatch {
		rules, live = nil, false
		details, rejected = provider.Details{Expected: provider.TypeName(want), Actual: provider.Display(w.value)}, true
	}
	for _, rule := range rules {
		if !rule.Permits(value) {
			details, rejected = provider.Details{Expected: rule.Expectation(name), Actual: provider.Display(value)}, true
		}
	}
	if !rejected && live {
		details, rejected = m.Provider.Probe(m.ctx, resource, name, vals, nested, baseline, value)
	}
	if rejected && !impossible(w.when) {
		m.possible++
		m.addDetails(details, "TFCK_VALUE", "warning", "This value can reach "+name+", which does not accept it", w.at, use)
		m.possible--
	}
}

// eachValue follows a field of each.value to the input that for_each iterates.
func (r *reach) eachValue(m *module, tr hcl.Traversal, field []string) {
	d := r.owners[m]
	if d == nil || d.block == nil || len(tr) < 3 || traversalName(tr[1]) != "value" {
		return
	}
	steps, ok := traversalSteps(tr[2:])
	source := m.attributesOf(d.block.Body)["for_each"]
	if !ok || source == nil {
		return
	}
	field = append(append([]string{anyElement}, steps...), field...)
	e := source.Expr
	for range 8 {
		path := attrPath(e)
		if local := m.items[path]; strings.HasPrefix(path, "local.") && local != nil && local.expr != nil {
			e = local.expr
			continue
		}
		if parts := strings.Split(path, "."); parts[0] == "var" && len(parts) > 1 && m.items["var."+parts[1]] != nil {
			if input := m.items["var."+parts[1]]; input.done && omittable(input, append(parts[2:], field...)) {
				r.nulls = append(r.nulls, nullReach{tr.SourceRange(), r.when})
			}
		}
		return
	}
}

// omittable reports whether a caller can leave out an attribute that has no
// default, so that it is null.
func omittable(d *decl, field []string) bool {
	if d.optional == cty.NilType {
		return false
	}
	t, defaults := d.optional, d.defaults
	for i, name := range field {
		switch {
		case name == anyElement && (t.IsMapType() || t.IsListType() || t.IsSetType()):
			t, name = t.ElementType(), ""
		case t.IsMapType():
			t, name = t.ElementType(), ""
		case t.IsObjectType() && t.HasAttribute(name):
			if i == len(field)-1 {
				if !t.AttributeOptional(name) {
					return false
				}
				if defaults == nil {
					return true
				}
				def, ok := defaults.DefaultValues[name]
				return !ok || def.IsNull()
			}
			t = t.AttributeType(name)
		default:
			return false
		}
		if defaults != nil {
			defaults = defaults.Children[name]
		}
	}
	return false
}

// readsOnlyInputs excludes try(aws_x.y[0], null), which only guards against an
// expansion without instances.
func readsOnlyInputs(e hcl.Expression) bool {
	for _, tr := range e.Variables() {
		if root := tr.RootName(); root != "var" && root != "each" {
			return false
		}
	}
	return true
}

// checkReachingNull reports a null that callers in view can pass to an
// operation that fails on it. Whether an unknown caller might pass null is a
// question for the strict profile.
func (m *module) checkReachingNull(e hcl.Expression) {
	if m.assume != nil || m.validating || m.current == nil {
		return
	}
	if strings.HasPrefix(attrPath(e), "each.") && len(m.blockGates) > 0 {
		return // The dynamic block may exist only if the attribute is set.
	}
	r := reach{steps: 256, gates: m.expansionInputs(m.blockGates), owners: map[*module]*decl{m: m.current}, when: m.existence(m.blockGates)}
	if m.current.block == nil || m.current.block.Type == "variable" {
		r.gates, r.owners = nil, nil
	}
	r.walk(m, e, nil, nil)
	for _, null := range r.nulls {
		key := probeKey{"null", "", attrPath(e), null.at}
		if m.probed[key] || impossible(null.when) {
			continue
		}
		if m.probed == nil {
			m.probed = map[probeKey]bool{}
		}
		m.probed[key] = true
		m.possible++
		m.add("TFCK_NULL_USE", "warning", "This can be null and reaches an operation that fails on null", null.at, e.Range())
		m.possible--
	}
}
