package analysis

import (
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func (m *module) instances(key string, b *hcl.Block) cty.Value {
	var a hcl.Attributes
	var config hcl.Body
	if b.Type == "module" {
		a = m.moduleAttributes(b)
		m.calls[b.Labels[0]].attrs = a
	} else if b.Type == "action" {
		body, _, _ := b.Body.PartialContent(languageBodies["action"])
		a = body.Attributes
		m.providerReference(b, a)
		if len(body.Blocks) > 0 {
			config = body.Blocks[0].Body
			for _, duplicate := range body.Blocks[1:] {
				m.add("TFCK_DUPLICATE", "error", "Duplicate action config block", duplicate.DefRange, body.Blocks[0].DefRange)
			}
		}
	} else {
		var body *hcl.BodyContent
		body, config = m.resourceMetadata(b)
		a = body.Attributes
	}
	m.dependsOn(a)
	empty := func(scope bindings) {
		m.incompleteIgnoreBody(b.Body)
		m.checkStaticReferences(a, nil)
		if config != nil {
			m.checkNestedBody(config, scope)
		}
		m.checkNestedReferences(b.Body, scope)
		if b.Type == "resource" {
			m.checkProvisioners(b.Body, nil)
		}
		if b.Type == "resource" || b.Type == "data" {
			m.emptyEphemeral(b, a, m.attributesOf(config), scope)
		}
		if b.Type == "module" {
			m.validateModule(b, a, scope)
		} else {
			m.validateBody(key, b, a, config, scope)
		}
	}
	instance := 0
	one := func(scope bindings) cty.Value {
		if len(scope) > 0 {
			instance++
		}
		if m.Trace {
			for _, id := range sorted(scope) {
				obj := scope[id]
				for _, field := range sorted(obj.Type().AttributeTypes()) {
					node := m.node(m.prefix+key+"."+id+"."+field, obj.GetAttr(field), b.DefRange, sorted(m.current.deps))
					node.Kind = "binding"
					node.Instance = instance
					node.Virtual = m.possible > 0
					m.report.Nodes = append(m.report.Nodes, node)
				}
			}
		}
		var allowed bool
		m.budget, allowed = expansionSlot(m.budget)
		if !allowed || m.ctx.Err() != nil {
			m.add("TFCK_LIMIT", "deferred", "Expansion budget exceeded", b.DefRange)
			return cty.DynamicVal
		}
		if b.Type == "module" {
			call := m.calls[b.Labels[0]]
			child := m.child(b, a, scope)
			if child == nil {
				call.unavailable = append(call.unavailable, scope)
				return cty.DynamicVal
			}
			index := len(call.instances)
			child.instancePath = append(slices.Clone(m.instancePath), addressStep{key, instanceKey(scope)})
			call.instances = append(call.instances, child)
			m.children = append(m.children, child)
			return cty.NumberIntVal(int64(index))
		}
		if b.Type == "action" {
			m.checkAction(b, a, config, scope)
			return cty.DynamicVal
		}
		return m.resource(key, b, a, config, scope, instance)
	}
	if x := a["count"]; x != nil {
		if a["for_each"] != nil {
			m.add("TFCK_META", "error", "Cannot combine count and for_each", x.Range)
			return cty.DynamicVal
		}
		before := m.report.Errors
		m.expanding = true
		raw := m.evalExpansion(x.Expr)
		m.expanding = false
		if severity := marks.Status(raw, "ephemeral"); severity != "" {
			m.add("TFCK_EPHEMERAL", severity, "count cannot use an ephemeral value", x.Expr.Range())
			if severity == "error" {
				return cty.DynamicVal
			}
		}
		n, countMarks := raw.Unmark()
		for mark := range countMarks {
			if !marks.IsPayload(mark) {
				delete(countMarks, mark)
			}
		}
		m.checkMetaNull(x.Expr)
		v, err := convert.Convert(n, cty.Number)
		if err != nil || v.IsNull() {
			m.add("TFCK_COUNT", "error", "Invalid count", x.Range)
			return cty.DynamicVal
		}
		m.warnCoercion(x.Expr, x.Expr.Range(), n.Type(), v.Type())
		at := func(i cty.Value) cty.Value {
			return one(bindings{"count": cty.ObjectVal(bindings{"index": i.WithMarks(countMarks)})})
		}
		if !v.IsKnown() {
			dep := expansionUnknown
			walk := expansionWalkBudget
			if m.report.Errors == before {
				dep = walk.expr(m, x.Expr, nil, false, nil)
			}
			proof := expansionWalkBudget
			proven := m.report.Errors == before && proof.count(m, x.Expr, v)
			warn, deferred := countExpansionDecision(dep, proven)
			if warn {
				m.applyKeys("Count may depend on an attribute computed at apply. If one plan creates that object as well, Terraform rejects it", x.Range)
			}
			if deferred {
				m.add("TFCK_COUNT", "deferred", "Count depends on unknown inputs", x.Range)
			}
			m.current.virtual = true
			m.possible++
			var samples []cty.Value
			if created, ok := m.created(x.Expr, cty.Number); ok {
				if n, acc := created.AsBigFloat().Int64(); acc == 0 && n > 0 && n <= maxCreated && (b.Type != "module" || n == 1) {
					for i := range n {
						samples = append(samples, at(cty.NumberIntVal(i)))
					}
				}
			}
			if samples == nil {
				samples = append(samples, at(cty.UnknownVal(cty.Number).RefineNotNull()))
			}
			sample := sameValue(samples)
			m.possible--
			result := cty.UnknownVal(cty.List(sample.Type()))
			if lower, _ := v.Range().NumberLowerBound(); lower.IsKnown() {
				if n, acc := lower.AsBigFloat().Int64(); acc == 0 && n > 0 && n <= int64(m.budget) {
					result = result.Refine().CollectionLengthLowerBound(int(n)).NewValue()
				}
			}
			return marks.WithElement(result.WithMarks(countMarks), sample)
		}
		size, acc := v.AsBigFloat().Int64()
		if acc != 0 || size < 0 {
			m.add("TFCK_COUNT", "error", "Expected nonnegative integer", x.Range)
			return cty.DynamicVal
		}
		if size > int64(m.budget) {
			m.add("TFCK_LIMIT", "deferred", "Count exceeds budget", x.Range)
			return cty.DynamicVal
		}
		if size == 0 {
			empty(bindings{"count": cty.ObjectVal(bindings{"index": cty.UnknownVal(cty.Number)})})
		}
		out := make([]cty.Value, 0, size)
		for i := range size {
			if m.ctx.Err() != nil {
				return cty.DynamicVal
			}
			// Nested modules consume the same budget after the initial size check.
			if m.budget <= 0 {
				m.add("TFCK_LIMIT", "deferred", "Count exceeds remaining budget", x.Range)
				return cty.DynamicVal
			}
			out = append(out, at(cty.NumberIntVal(i)))
		}
		return cty.TupleVal(out).WithMarks(countMarks)
	}
	x := a["for_each"]
	if x == nil {
		return one(bindings{})
	}
	before := m.report.Errors
	m.expanding = true
	raw := m.evalExpansion(x.Expr)
	m.expanding = false
	m.checkMetaNull(x.Expr)
	outer, payload := marks.Split(raw)
	v, keyMarks := outer.Unmark()
	t := v.Type()
	if t.IsSetType() {
		_, keyMarks = marks.Uncertain(raw).UnmarkDeep()
	}
	if _, ephemeral := keyMarks["ephemeral"]; ephemeral {
		m.add("TFCK_EPHEMERAL", "error", "for_each keys cannot depend on an ephemeral value", x.Expr.Range())
		return cty.DynamicVal
	}
	for mark := range keyMarks {
		if !marks.IsPayload(mark) {
			m.add("TFCK_KEY", "error", "Marked instance keys are not permitted", x.Range)
			return cty.DynamicVal
		}
	}
	keyValue := cty.UnknownVal(cty.String).RefineNotNull().WithMarks(keyMarks)
	if marks.Status(keyValue, "ephemeral") == "deferred" {
		m.add("TFCK_EPHEMERAL", "deferred", "for_each keys may depend on an ephemeral value", x.Expr.Range())
	}
	if marks.Status(keyValue, "sensitive") == "deferred" {
		m.add("TFCK_SENSITIVE", "deferred", "for_each keys may depend on a sensitive value", x.Expr.Range())
	}
	if v.IsNull() || t != cty.DynamicPseudoType && !t.IsMapType() && !t.IsObjectType() && !(t.IsSetType() && (t.ElementType() == cty.String || t.ElementType() == cty.DynamicPseudoType)) {
		m.add("TFCK_EACH", "error", "Expected a map, object or set of strings", x.Range)
		return cty.DynamicVal
	}
	m.current.eachType = cty.Object(map[string]cty.Type{
		"key": cty.String, "value": iteratedType(m.exactType(x.Expr, nil, 0)),
	})
	at := func(k, item cty.Value) cty.Value {
		return one(eachBindings(k, item))
	}
	if !v.IsKnown() && t.IsObjectType() {
		vals := bindings{}
		for k := range t.AttributeTypes() {
			vals[k] = v.GetAttr(k)
		}
		v = cty.ObjectVal(vals)
	}
	if !v.IsKnown() || t.IsSetType() && !v.IsWhollyKnown() {
		dep := expansionUnknown
		if m.report.Errors == before {
			walk := expansionWalkBudget
			dep = walk.expr(m, x.Expr, nil, true, nil)
		}
		item := cty.DynamicVal
		if payload != cty.NilVal {
			item = payload
		} else if t.IsCollectionType() {
			item = cty.UnknownVal(t.ElementType())
		}
		m.current.virtual = true
		m.possible++
		if t.IsSetType() {
			item = keyValue
		}
		var samples []cty.Value
		if created, ok := m.created(x.Expr, t); ok && created.LengthInt() <= maxCreated && (b.Type != "module" || created.LengthInt() == 1) {
			for it := created.ElementIterator(); it.Next(); {
				if k, item := it.Element(); k.Type() == cty.String && !k.IsNull() {
					samples = append(samples, at(k.WithMarks(keyMarks), item.WithMarks(keyMarks)))
				}
			}
		}
		if samples == nil {
			samples = append(samples, at(keyValue, item.WithMarks(keyMarks)))
		}
		sample := sameValue(samples)
		m.possible--
		stringSet := t.IsSetType() && t.ElementType() == cty.String
		warn, deferred := keysExpansionDecision(dep, t.IsMapType() || t.IsObjectType() || m.alwaysMapping(x.Expr, 0), stringSet)
		if warn {
			m.applyKeys("Instance keys may depend on an attribute computed at apply. If one plan creates that object as well, Terraform rejects it", x.Range)
		}
		if deferred {
			m.add("TFCK_KEYS", "deferred", "Instance keys depend on unknown inputs", x.Range)
		}
		if m.Strict && !m.Concrete && dep == expansionPlan && stringSet && !nonNullSetKeys(v) && !expansionNonNullElements(m, x.Expr, 0) {
			m.possible++
			m.add("TFCK_NULL_META", "warning", "An input set may contain a null instance key", x.Expr.Range())
			m.possible--
		}
		return marks.WithElement(cty.UnknownVal(cty.Map(sample.Type())).WithMarks(keyMarks), sample)
	}
	if v.LengthInt() == 0 {
		empty(eachBindings(cty.UnknownVal(cty.String), cty.DynamicVal))
	}
	out := bindings{}
	for it := v.ElementIterator(); it.Next(); {
		if m.ctx.Err() != nil {
			return cty.DynamicVal
		}
		if m.budget <= 0 {
			m.add("TFCK_LIMIT", "deferred", "Instance limit exceeded", x.Range)
			return cty.DynamicVal
		}
		k, item := it.Element()
		if k.IsNull() {
			m.add("TFCK_KEY", "error", "Null instance key", x.Range)
			continue
		}
		out[k.AsString()] = at(k.WithMarks(keyMarks), item.WithMarks(keyMarks))
	}
	return cty.ObjectVal(out).WithMarks(keyMarks)
}

// maxCreated bounds the instances that are analyzed one by one although it is
// not known whether they exist.
const maxCreated = 16

// created returns the number or the entries of the instances in case there are
// any, for an expression such as var.create ? length(var.rules) : 0. The
// condition is open, but one arm means none, and the other is known.
func (m *module) created(e hcl.Expression, want cty.Type) (cty.Value, bool) {
	for range 4 {
		inner := unparen(e)
		tr, ok := inner.(*hclsyntax.ScopeTraversalExpr)
		if !ok {
			e = inner
			break
		}
		d := m.items[referenceKey(tr.Traversal)]
		if tr.Traversal.RootName() != "local" || len(tr.Traversal) != 2 || d == nil || d.expr == nil {
			return cty.NilVal, false
		}
		e = d.expr
	}
	x, ok := e.(*hclsyntax.ConditionalExpr)
	if !ok {
		return cty.NilVal, false
	}
	none := func(v cty.Value) bool {
		if want == cty.Number {
			return v.Type() == cty.Number && v.RawEquals(cty.Zero)
		}
		return v.CanIterateElements() && v.LengthInt() == 0
	}
	arm := func(e hcl.Expression) (cty.Value, bool) {
		v := m.valueOutside(e)
		if v.IsMarked() || !v.IsKnown() || v.IsNull() || v.Type().IsSetType() && !v.IsWhollyKnown() {
			return cty.NilVal, false
		}
		return v, want == cty.Number && v.Type() == cty.Number || want != cty.Number && v.CanIterateElements()
	}
	yes, ok := arm(x.TrueResult)
	no, ok2 := arm(x.FalseResult)
	if !ok || !ok2 || none(yes) == none(no) {
		return cty.NilVal, false
	}
	if none(yes) {
		yes = no
	}
	if converted, err := convert.Convert(yes, want); err == nil {
		yes = converted
	}
	return yes, yes.Type() == cty.Number || yes.Type().IsMapType() || yes.Type().IsObjectType() || yes.Type().IsSetType()
}

// evalExpansion evaluates count or for_each. An unknown condition can still have
// one outcome, as in local.enabled && var.create ? 1 : 0 if create is false.
func (m *module) evalExpansion(e hcl.Expression) cty.Value {
	v := m.eval(e, nil)
	if v.IsKnown() {
		return v
	}
	x, ok := unparen(e).(*hclsyntax.ConditionalExpr)
	if !ok {
		return v
	}
	arm := x.TrueResult
	switch m.certain(x.Condition) {
	case cty.True:
	case cty.False:
		arm = x.FalseResult
	default:
		return v
	}
	// The other arm still takes part in the type: [] becomes a set with toset(...).
	if out, err := convert.Convert(m.eval(arm, nil), v.Type()); err == nil {
		return out
	}
	return v
}

// certain returns the value of a condition that one operand decides alone.
func (m *module) certain(e hcl.Expression) cty.Value {
	x, ok := unparen(e).(*hclsyntax.BinaryOpExpr)
	if !ok || x.Op != hclsyntax.OpLogicalAnd && x.Op != hclsyntax.OpLogicalOr {
		if v := m.valueOutside(e); !v.IsMarked() && v.IsKnown() && !v.IsNull() && v.Type() == cty.Bool {
			return cty.BoolVal(v.True())
		}
		return cty.NilVal
	}
	decides := cty.BoolVal(x.Op == hclsyntax.OpLogicalOr)
	if m.certain(x.LHS) == decides || m.certain(x.RHS) == decides {
		return decides
	}
	return cty.NilVal
}

// sameValue stands for any of the instances.
func sameValue(samples []cty.Value) cty.Value {
	for _, v := range samples[1:] {
		if !v.RawEquals(samples[0]) {
			if v.Type().Equals(samples[0].Type()) {
				return cty.UnknownVal(v.Type())
			}
			return cty.DynamicVal
		}
	}
	return samples[0]
}

// Terraform checks argument lifetime even when a managed resource or data
// source has no instances. Unlike validateBody, this follows marks of inputs.
func (m *module) emptyEphemeral(b *hcl.Block, meta, attrs hcl.Attributes, scope bindings) {
	resource := m.resourceSchema(b, meta)
	ty := m.Provider.Type(resource)
	if !ty.IsObjectType() {
		return
	}
	vals := bindings{}
	// shortcut: marks inside native nested blocks are not followed here.
	for _, name := range sorted(attrs) {
		a := attrs[name]
		if ty.HasAttribute(name) && len(a.Expr.Variables()) > 0 {
			vals[name] = m.valueForMarks(a.Expr, scope)
		}
	}
	for _, d := range m.Provider.EphemeralDiagnostics(resource, vals, nil) {
		r, _ := m.providerLocation(providerSource{header: b.DefRange, attrs: attrs}, &d)
		m.add(d.Code, d.Severity, d.Message, r)
	}
}

func nonNullSetKeys(v cty.Value) bool {
	if !v.IsKnown() {
		return v.Range().LengthUpperBound() == 0
	}
	for it := v.ElementIterator(); it.Next(); {
		key, _ := it.Element()
		if !key.Range().DefinitelyNotNull() {
			return false
		}
	}
	return true
}

func dynamicIterator(name string, attrs hcl.Attributes) string {
	if a := attrs["iterator"]; a != nil {
		return hcl.ExprAsKeyword(a.Expr)
	}
	return name
}

func iteratorScope(scope bindings, name string, value cty.Value) bindings {
	inner := make(bindings, len(scope)+1)
	maps.Copy(inner, scope)
	inner[name] = value
	return inner
}

type providerSource struct {
	header hcl.Range
	body   hcl.Body
	attrs  hcl.Attributes
	scope  bindings
	depth  int
	path   string                  // Names of the enclosing blocks, each followed by a dot.
	gates  []hcl.Expression        // Collections of the enclosing dynamic blocks.
	absent *provider.BlockInstance // Content of a dynamic block without entries.
}

func (m *module) nested(body hcl.Body, scope bindings, vals bindings, sources *[]providerSource, depth int, schema string) provider.NestedBlocks {
	native, ok := body.(*hclsyntax.Body)
	if !ok {
		return nil
	}
	grouped := provider.NestedBlocks{}
	gates := len(m.blockGates)
	defer func() { m.blockGates = m.blockGates[:gates] }()
	for _, block := range native.Blocks {
		if m.ctx.Err() != nil {
			break
		}
		m.blockGates = m.blockGates[:gates]
		add := func(name string, b hcl.Body, header hcl.Range, scope bindings, label cty.Value, sample bool) {
			obj := bindings{}
			attrs := m.attributesOf(b)
			for _, k := range sorted(attrs) {
				obj[k] = m.eval(attrs[k].Expr, scope)
			}
			outer := m.blockPath
			m.blockPath += name + "."
			path := m.blockPath
			children := m.nested(b, scope, obj, sources, depth+1, schema)
			m.blockPath = outer
			group := grouped[name]
			item := provider.BlockInstance{Value: cty.ObjectVal(obj), Children: children, Label: label, Sample: sample}
			if sources != nil {
				if _, bound := scope["each"]; bound && m.current != nil && m.current.eachType == cty.NilType {
					// A dynamic iterator named each is not the resource's for_each binding.
					scope = maps.Clone(scope)
					delete(scope, "each")
				}
				*sources = append(*sources, providerSource{header: header, body: b, attrs: attrs, scope: scope, depth: depth, path: path, gates: slices.Clone(m.blockGates)})
				item.Source = len(*sources)
			}
			group.Instances = append(group.Instances, item)
			grouped[name] = group
		}
		if block.Type != "dynamic" {
			label := cty.NilVal
			if len(block.Labels) > 0 {
				label = cty.StringVal(block.Labels[0])
			}
			add(block.Type, block.Body, block.DefRange(), scope, label, false)
			continue
		}
		if len(block.Labels) != 1 {
			m.add("TFCK_DYNAMIC", "error", "Invalid dynamic block", block.DefRange())
			continue
		}
		name := block.Labels[0]
		attrs := m.attributesOf(block.Body)
		iter := dynamicIterator(name, attrs)
		if iter == "" {
			m.add("TFCK_DYNAMIC", "error", "Expected a single iterator name", block.DefRange())
			continue
		}
		a := attrs["for_each"]
		if a != nil {
			m.blockGates = append(m.blockGates, a.Expr)
		}
		contents := m.blocksOf(block.Body, "content")
		if a == nil || len(contents) != 1 {
			m.add("TFCK_DYNAMIC", "error", "Expected for_each and one content block", block.DefRange())
			continue
		}
		before := m.report.Errors
		outer, payload := marks.Split(m.eval(a.Expr, scope))
		coll, outerMarks := outer.Unmark()
		labels := attrs["labels"]
		t := coll.Type()
		if coll.IsNull() || t != cty.DynamicPseudoType && !coll.CanIterateElements() {
			m.add("TFCK_DYNAMIC", "error", "Invalid dynamic collection", a.Range)
			continue
		}
		at := func(key, value cty.Value, sample bool) {
			if iter == "each" && m.current != nil {
				// This iterator shadows the resource's own each.
				outer := m.current.eachType
				m.current.eachType = cty.NilType
				defer func() { m.current.eachType = outer }()
			}
			item := cty.ObjectVal(bindings{"key": key, "value": value}).WithMarks(outerMarks)
			inner := iteratorScope(scope, iter, item)
			label := cty.NilVal
			if labels != nil {
				v, vmarks := m.eval(labels.Expr, inner).Unmark()
				label = cty.DynamicVal.WithMarks(vmarks)
				if v.IsKnown() && !v.IsNull() && (v.Type().IsListType() || v.Type().IsTupleType()) {
					switch v.LengthInt() {
					case 0:
						label = cty.NilVal
					case 1:
						if converted, err := provider.Text(v.Index(cty.Zero)); err == nil {
							label = converted.WithMarks(vmarks)
						}
					}
				}
			}
			add(name, contents[0].Body, contents[0].DefRange, inner, label, sample)
		}
		unknownCount := func(bounds collectionBounds) {
			group := grouped[name]
			upper := bounds.upper
			if group.UnknownCount {
				if group.AdditionalMax == 0 {
					upper = math.MaxInt
				} else {
					upper = sumLengths(int(group.AdditionalMax), upper)
				}
			}
			group.UnknownCount = true
			group.AdditionalMin = uint64(sumLengths(int(group.AdditionalMin), bounds.lower))
			group.AdditionalMax = 0
			if upper != math.MaxInt {
				group.AdditionalMax = uint64(upper)
			}
			grouped[name] = group
		}
		reserve := func() bool {
			if m.ctx.Err() != nil {
				return false
			}
			var allowed bool
			m.budget, allowed = expansionSlot(m.budget)
			if !allowed {
				m.add("TFCK_LIMIT", "deferred", "Dynamic expansion exceeds budget", a.Range)
				return false
			}
			return true
		}
		bounds := valueBounds(coll)
		unknown := !coll.IsKnown() || t.IsSetType() && !coll.Length().IsKnown()
		if unknown && !m.validating && m.report.Errors == before && bounds.lower != bounds.upper {
			bounds = m.collectionBounds(a.Expr, scope, coll)
		}
		if depth == 1 && schema != "" && m.Provider.PlainAttribute(schema, name) {
			m.unsupportedName("TFCK_BLOCK", "Unsupported dynamic block target", name, nil, block.LabelRanges[0])
			continue
		}
		if unknown && bounds.upper != 0 {
			unknownCount(bounds)
			key, value := dynamicElement(t)
			if payload != cty.NilVal {
				value = payload
			}
			if value.Type() == cty.DynamicPseudoType && m.readsUnguarded(contents[0].Body, iter) {
				m.add("TFCK_DYNAMIC", "deferred", "Dynamic block element type is unknown", a.Range)
			}
			if reserve() {
				m.possible++
				m.unevaluated++
				at(key, value, true)
				m.unevaluated--
				m.possible--
			}
			continue
		}
		if bounds.upper == 0 {
			m.incompleteIgnoreBody(contents[0].Body)
			if depth == 1 && schema != "" {
				ty := m.Provider.Type(schema)
				if ty.IsObjectType() && !ty.HasAttribute(name) {
					m.unsupportedName("TFCK_BLOCK", "Unsupported dynamic block target", name, nil, block.LabelRanges[0])
				}
			}
			inner := iteratorScope(scope, iter, cty.DynamicVal)
			if labels != nil {
				m.checkReferenceExpr(labels.Expr, inner)
			}
			m.checkNestedBody(contents[0].Body, inner)
			if sources != nil && m.assume == nil {
				m.absentContent(name, contents[0], sources, depth, m.blockPath)
			}
			continue
		}
		remaining := coll.LengthInt()
		for it := coll.ElementIterator(); it.Next(); remaining-- {
			if !reserve() {
				unknownCount(collectionBounds{remaining, remaining})
				break
			}
			k, v := it.Element()
			at(k, v, false)
		}
	}
	for name, group := range grouped {
		if _, both := vals[name]; both {
			group.Argument = true
			grouped[name] = group
		}
		vals[name] = nestedValue(group)
	}
	return grouped
}

// absentContent records the shape of a block that no entry of a collection
// creates here. Only constants have values: the rest of the content may rely
// on the entry that is missing.
func (m *module) absentContent(name string, block *hcl.Block, sources *[]providerSource, depth int, outer string) {
	body, ok := block.Body.(*hclsyntax.Body)
	if !ok {
		return
	}
	path, attrs, vals, children := outer+name+".", m.attributesOf(body), bindings{}, provider.NestedBlocks{}
	for k, a := range attrs {
		vals[k] = m.valueOutside(a.Expr)
		if len(m.syntaxOf(a.Expr).variables) > 0 {
			vals[k] = cty.DynamicVal
		}
	}
	for _, inner := range body.Blocks {
		child, content := inner.Type, inner.AsHCLBlock()
		if child == "dynamic" && len(inner.Labels) == 1 {
			contents := m.blocksOf(inner.Body, "content")
			if child = inner.Labels[0]; len(contents) != 1 {
				continue
			}
			content = contents[0]
		}
		vals[child], children[child] = cty.DynamicVal, provider.BlockGroup{UnknownCount: true}
		m.absentContent(child, content, sources, depth+1, path)
	}
	*sources = append(*sources, providerSource{header: block.DefRange, body: body, attrs: attrs, depth: depth, path: path,
		absent: &provider.BlockInstance{Value: cty.ObjectVal(vals), Children: children}})
}

func dynamicElement(t cty.Type) (key, value cty.Value) {
	kt, vt := cty.String, cty.DynamicPseudoType
	switch {
	case t.IsCollectionType():
		vt = t.ElementType()
		if t.IsSetType() {
			kt = vt
		} else if t.IsListType() {
			kt = cty.Number
		}
	case t.IsTupleType(), t.IsObjectType():
		var types []cty.Type
		if t.IsTupleType() {
			kt = cty.Number
			types = t.TupleElementTypes()
		} else {
			for _, ty := range t.AttributeTypes() {
				types = append(types, ty)
			}
		}
		if len(types) > 0 {
			vt = types[0]
			for _, ty := range types[1:] {
				if !ty.Equals(vt) {
					// Heterogeneous entries have no single safe representative type.
					vt = cty.DynamicPseudoType
					break
				}
			}
		}
	default:
		kt = cty.DynamicPseudoType
	}
	key = cty.UnknownVal(kt)
	if !t.IsSetType() && kt != cty.DynamicPseudoType {
		key = key.RefineNotNull()
	}
	return key, cty.UnknownVal(vt)
}
func nestedValue(group provider.BlockGroup) cty.Value {
	if group.UnknownCount {
		v := cty.DynamicVal
		for _, item := range group.Instances {
			v = marks.WithPossible(v, item.Value)
		}
		return v
	}
	items := make([]cty.Value, 0, len(group.Instances))
	keyed := bindings{}
	for _, item := range group.Instances {
		if label := item.Label; label != cty.NilVal {
			if !label.IsKnown() || label.IsNull() || label.IsMarked() {
				return cty.DynamicVal.WithMarks(label.Marks())
			}
			keyed[label.AsString()] = item.Value
		} else {
			items = append(items, item.Value)
		}
	}
	if len(keyed) != 0 {
		return cty.ObjectVal(keyed)
	}
	return cty.TupleVal(items)
}

func (m *module) resource(key string, b *hcl.Block, meta hcl.Attributes, config hcl.Body, scope bindings, instance int) cty.Value {
	if m.Disk != nil && m.Disk.Costs != nil && m.current != nil && !inInstalledModule(m.current.pos.Filename) {
		m.Disk.Costs.instance(key, m.current, !m.validating)
	}
	address := m.resourceProvider(b.Labels[0], meta["provider"])
	resource := m.resourceSchema(b, meta)
	t := m.Provider.Type(resource)
	vals := bindings{}
	attrs := m.attributesOf(config)
	for _, k := range sorted(attrs) {
		a := attrs[k]
		if !identifier(k) {
			m.add("TFCK_NAME", "error", "Invalid resource attribute identifier", a.NameRange)
			continue
		}
		v := m.eval(a.Expr, scope)
		m.checkResourceCoercion(t, k, a.Expr, v)
		if m.Trace {
			node := m.node(m.prefix+key+"."+k, m.Provider.MarkSensitive(resource, k, v), a.Expr.Range(), sorted(m.current.deps))
			node.Kind = "assignment"
			node.Instance = instance
			node.Virtual = m.possible > 0
			m.report.Nodes = append(m.report.Nodes, node)
		}
		vals[k] = v
	}
	var sources []providerSource
	var track *[]providerSource
	if t.IsObjectType() {
		track = &sources
	}
	nested := m.nested(config, scope, vals, track, 1, resource)
	conditions := m.conditions
	if m.validating {
		conditions = m.validateConditions
	}
	for _, l := range m.blocksOf(b.Body, "lifecycle") {
		conditions(l.Body, "precondition", scope)
	}
	// The object itself is known once its arguments are.
	result := cty.DynamicVal
	defer func() {
		self := iteratorScope(scope, "self", result)
		if b.Type == "resource" {
			m.checkProvisioners(b.Body, self)
		}
		for _, l := range m.blocksOf(b.Body, "lifecycle") {
			conditions(l.Body, "postcondition", self)
		}
	}()
	if native, ok := config.(*hclsyntax.Body); ok {
		for _, inner := range native.Blocks {
			// Of an argument with a type, the provider's schema says so.
			if m.Provider.PlainAttribute(resource, inner.Type) && m.Provider.FieldType(resource, inner.Type) == cty.DynamicPseudoType {
				m.addDetails(provider.Details{Expected: inner.Type + " = {...}"}, "TFCK_BLOCK", "error", inner.Type+" is an argument, not a block", inner.DefRange())
			}
		}
	}
	var diagnostics []provider.Diagnostic
	if address != "" {
		diagnostics = m.Provider.ValidateBlocks(m.ctx, resource, vals, nested)
		if m.current.virtual {
			m.confirmRejections(resource, vals, nested, diagnostics)
		}
		m.checkValidation(resource, attrs, vals, nested, diagnostics)
		m.checkReachable(resource, "", attrs, scope, nil, vals, nested, diagnostics)
		for i, s := range sources {
			if s.absent != nil {
				for _, d := range m.Provider.ValidateAbsent(m.ctx, resource, s.path, *s.absent) {
					d.Source = i + 1
					diagnostics = append(diagnostics, d)
				}
				continue
			}
			m.checkReachable(resource, s.path, s.attrs, s.scope, s.gates, nil, nil, nil)
		}
		if b.Type != "ephemeral" {
			diagnostics = append(diagnostics, m.Provider.EphemeralDiagnostics(resource, vals, nested)...)
		}
	}
	m.addProviderDiagnostics(resource, providerSource{header: b.DefRange, body: config, attrs: attrs, scope: scope}, t.IsObjectType(), sources, diagnostics)
	if t.IsObjectType() {
		for k, typ := range t.AttributeTypes() {
			if v, ok := vals[k]; ok {
				vals[k] = builtin.NormalizeSetLengths(m.Provider.ResultValue(resource, k, v))
			} else {
				vals[k] = cty.UnknownVal(typ)
			}
			vals[k] = m.Provider.MarkResult(resource, k, vals[k])
		}
		if input, ok := attrs["input"]; ok && input != nil && b.Type == "resource" && b.Labels[0] == "terraform_data" {
			raw, inputMarks := vals["input"].UnmarkDeep() // The one provider that Terraform contains.
			vals["output"] = cty.UnknownVal(raw.Type()).WithMarks(inputMarks)
		}
		result = cty.ObjectVal(vals)
	} else {
		if m.missingType(b, resource) {
			return result
		}
		message := "Provider schema unavailable"
		if address != "" {
			message += " for " + address
		}
		m.add("TFCK_SCHEMA", "deferred", message+". Run tfck init to fill the schema cache, or pass --schema FILE.", b.DefRange)
	}
	if b.Type == "ephemeral" {
		result = result.Mark("ephemeral")
	}
	return result
}

// confirmRejections defers a rejection that depends on treating an argument of a
// representative as set. A provider counts an unknown value as set, while the
// same argument can be null in every real instance.
func (m *module) confirmRejections(resource string, vals bindings, nested provider.NestedBlocks, ds []provider.Diagnostic) {
	rejected := func(d provider.Diagnostic) bool { return d.Code == "TFCK-V010" && d.Severity == "error" }
	if !slices.ContainsFunc(ds, rejected) {
		return
	}
	null := maps.Clone(vals)
	changed := false
	for k, v := range vals {
		raw, marks := v.Unmark()
		if !raw.IsKnown() && !raw.Range().DefinitelyNotNull() {
			null[k], changed = cty.NullVal(raw.Type()).WithMarks(marks), true
		}
	}
	if !changed {
		return
	}
	again := m.Provider.ValidateBlocks(m.ctx, resource, null, nested)
	for i, d := range ds {
		if rejected(d) && !slices.ContainsFunc(again, func(x provider.Diagnostic) bool {
			return rejected(x) && x.Attribute == d.Attribute && x.Source == d.Source && x.ProviderMessage == d.ProviderMessage
		}) {
			ds[i] = provider.Diagnostic{Code: "TFCK-V008", Severity: "deferred", Attribute: d.Attribute, Source: d.Source, Message: "A provider constraint depends on an unknown value."}
		}
	}
}

func (m *module) addProviderDiagnostics(resource string, root providerSource, schema bool, sources []providerSource, diagnostics []provider.Diagnostic) {
	m.noteIgnoreProvider(resource, root.attrs, schema, diagnostics)
	for _, d := range diagnostics {
		source := root
		if d.Source != 0 {
			source = sources[d.Source-1]
		}
		if a := source.attrs[d.Attribute[strings.LastIndex(d.Attribute, ".")+1:]]; a != nil && m.possible > 0 && (d.Code == "TFCK-V002" || d.Code == "TFCK-V007") && d.Severity == "error" && len(m.syntaxOf(a.Expr).variables) > 0 {
			d.Severity = "warning" // What arrives there is no mistake if the instance is never created.
		}
		r, rel := m.providerLocation(source, &d)
		if m.environment != nil && d.Attribute != "" {
			// A nested argument path can contain an evaluated object key.
			if d.Code == "TFCK-V001" {
				d.Message = "Unsupported provider argument or block."
			} else if msg, ok := strings.CutSuffix(d.Message, " ("+d.Attribute+")."); ok {
				d.Message = msg + "."
			}
		}
		m.ruleSource = resource
		if d.Possible {
			m.possible++
		}
		m.addDetails(d.Details, d.Code, d.Severity, d.Message, r, rel...)
		if d.Possible {
			m.possible--
		}
		m.ruleSource = ""
	}
}

func (m *module) providerLocation(src providerSource, d *provider.Diagnostic) (hcl.Range, []hcl.Range) {
	parts := strings.Split(d.Attribute, ".")
	if src.depth >= len(parts) {
		return src.header, nil
	}
	name := parts[src.depth]
	leaf := src.depth == len(parts)-1
	if a := src.attrs[name]; a != nil {
		switch d.Code {
		case "TFCK_EPHEMERAL":
			return a.Expr.Range(), nil
		case "TFCK-V001", "TFCK-V003", "TFCK-V004":
			if leaf {
				return a.NameRange, nil
			}
			// An object expression is not an editable argument name for its fields.
			d.Suggestion = ""
		case "TFCK-V002":
			if _, native := src.body.(*hclsyntax.Body); native && leaf {
				return src.header, nil
			}
		}
		r := a.Expr.Range()
		if origin, via, ok := m.origin(a.Expr, src.scope); ok {
			return origin, append([]hcl.Range{r}, via...)
		}
		return r, nil
	}
	d.Suggestion = ""
	if body, ok := src.body.(*hclsyntax.Body); ok && name != "" && d.Code != "TFCK-V002" {
		var match *hclsyntax.Block
		for _, b := range body.Blocks {
			if b.Type == name || b.Type == "dynamic" && len(b.Labels) == 1 && b.Labels[0] == name {
				if match != nil {
					return src.header, nil
				}
				match = b
			}
		}
		if match != nil {
			return match.DefRange(), nil
		}
	}
	return src.header, nil
}
