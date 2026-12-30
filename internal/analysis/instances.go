package analysis

import (
	"maps"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func (m *module) instances(key string, b *hcl.Block) cty.Value {
	a := attributes(b.Body)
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
		m.budget--
		if m.budget < 0 || m.ctx.Err() != nil {
			m.add("TFCK_LIMIT", "deferred", "Expansion budget exceeded", b.DefRange)
			return cty.DynamicVal
		}
		if b.Type == "module" {
			args := map[string]input{}
			for _, k := range sorted(a) {
				switch k {
				case "source", "version", "providers", "for_each", "count", "depends_on":
					continue
				}
				e := a[k].Expr
				args[k] = input{m.eval(e, scope), e.Range(), e}
			}
			return m.child(b, a, args)
		}
		if b.Type == "ephemeral" {
			m.checkStaticReferences(a, scope)
			m.checkNestedReferences(b.Body, scope)
			m.add("TFCK_SCOPE", "deferred", "Ephemeral resource validation unavailable", b.DefRange)
			return cty.DynamicVal
		}
		return m.resource(key, b, a, scope, instance)
	}
	if x := a["count"]; x != nil {
		if a["for_each"] != nil {
			m.add("TFCK_META", "error", "Cannot combine count and for_each", x.Range)
			return cty.DynamicVal
		}
		before := m.report.Errors
		n, _ := m.eval(x.Expr, nil).Unmark()
		m.checkMetaNull(x.Expr)
		v, err := convert.Convert(n, cty.Number)
		if err != nil || v.IsNull() {
			m.add("TFCK_COUNT", "error", "Invalid count", x.Range)
			return cty.DynamicVal
		}
		m.warnCoercion(x.Expr, x.Expr.Range(), n.Type(), v.Type())
		at := func(i cty.Value) cty.Value { return one(bindings{"count": cty.ObjectVal(bindings{"index": i})}) }
		if !v.IsKnown() {
			dep := expansionUnknown
			walk := expansionWalkBudget
			if m.report.Errors == before {
				dep = walk.expr(m, x.Expr, nil, false, nil)
			}
			switch {
			case dep == expansionApply:
				m.applyKeys("Count may depend on an attribute computed at apply", x.Range)
			case dep != expansionPlan || !walk.count(m, x.Expr, v):
				m.add("TFCK_COUNT", "deferred", "Count depends on unknown inputs", x.Range)
			}
			m.possible++
			sample := at(cty.UnknownVal(cty.Number).RefineNotNull())
			m.possible--
			return cty.UnknownVal(cty.List(sample.Type()))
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
			m.checkStaticReferences(a, nil)
			m.checkNestedReferences(b.Body, nil)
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
		return cty.TupleVal(out)
	}
	x := a["for_each"]
	if x == nil {
		return one(bindings{})
	}
	before := m.report.Errors
	raw := m.eval(x.Expr, nil)
	m.checkMetaNull(x.Expr)
	v, marks := raw.Unmark()
	t := v.Type()
	if len(marks) > 0 || t.IsSetType() && raw.ContainsMarked() {
		m.add("TFCK_KEY", "error", "Marked instance keys are not permitted", x.Range)
		return cty.DynamicVal
	}
	if v.IsNull() || t != cty.DynamicPseudoType && !t.IsMapType() && !t.IsObjectType() && !(t.IsSetType() && (t.ElementType() == cty.String || t.ElementType() == cty.DynamicPseudoType)) {
		m.add("TFCK_EACH", "error", "Expected a map, object or set of strings", x.Range)
		return cty.DynamicVal
	}
	m.current.eachType = cty.Object(map[string]cty.Type{
		"key": cty.String, "value": iteratedType(m.exactType(x.Expr, nil, 0)),
	})
	at := func(k, item cty.Value) cty.Value {
		return one(bindings{"each": cty.ObjectVal(bindings{"key": k, "value": item})})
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
		if t.IsCollectionType() {
			item = cty.UnknownVal(t.ElementType())
		}
		m.possible++
		key := cty.UnknownVal(cty.String).RefineNotNull()
		if t.IsSetType() {
			item = key
		}
		sample := at(key, item)
		m.possible--
		switch {
		case dep == expansionApply:
			m.applyKeys("Instance keys may depend on an attribute computed at apply", x.Range)
		case dep != expansionPlan || t == cty.DynamicPseudoType || t.IsSetType() && t.ElementType() != cty.String:
			m.add("TFCK_KEYS", "deferred", "Instance keys depend on unknown inputs", x.Range)
		}
		return cty.UnknownVal(cty.Map(sample.Type()))
	}
	if v.LengthInt() == 0 {
		m.checkStaticReferences(a, nil)
		m.checkNestedReferences(b.Body, nil)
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
		out[k.AsString()] = at(k, item)
	}
	return cty.ObjectVal(out)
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

func (m *module) nested(body hcl.Body, scope bindings, vals bindings) {
	native, ok := body.(*hclsyntax.Body)
	if !ok {
		return
	}
	grouped := map[string][]cty.Value{}
	for _, block := range native.Blocks {
		if block.Type == "lifecycle" {
			m.conditions(block.Body, "precondition", scope)
			continue
		}
		if (block.Type == "connection" || block.Type == "provisioner") && m.current != nil && m.current.block != nil && m.current.block.Type == "resource" && m.current.block.Body == body {
			m.checkNestedBody(block.Body, scope)
			m.add("TFCK_SCOPE", "deferred", "Provisioner or connection validation unavailable", block.DefRange())
			continue
		}
		add := func(name string, b hcl.Body, scope bindings) {
			obj := bindings{}
			for k, a := range attributes(b) {
				obj[k] = m.eval(a.Expr, scope)
			}
			m.nested(b, scope, obj)
			grouped[name] = append(grouped[name], cty.ObjectVal(obj))
		}
		if block.Type != "dynamic" {
			add(block.Type, block.Body, scope)
			continue
		}
		if len(block.Labels) != 1 {
			m.add("TFCK_DYNAMIC", "error", "Invalid dynamic block", block.DefRange())
			continue
		}
		name := block.Labels[0]
		attrs := attributes(block.Body)
		iter := dynamicIterator(name, attrs)
		if iter == "" {
			m.add("TFCK_DYNAMIC", "error", "Expected a single iterator name", block.DefRange())
			continue
		}
		a := attrs["for_each"]
		contents := blocks(block.Body, "content")
		if a == nil || len(contents) != 1 {
			m.add("TFCK_DYNAMIC", "error", "Expected for_each and one content block", block.DefRange())
			continue
		}
		coll, marks := m.eval(a.Expr, scope).Unmark()
		if labels := attrs["labels"]; labels != nil {
			m.checkReferenceExpr(labels.Expr, iteratorScope(scope, iter, cty.DynamicVal))
		}
		if !coll.IsKnown() || (!coll.IsNull() && coll.CanIterateElements() && coll.LengthInt() == 0) {
			m.checkNestedBody(contents[0].Body, iteratorScope(scope, iter, cty.DynamicVal))
		}
		if !coll.IsKnown() {
			vals[name] = cty.DynamicVal
			m.add("TFCK_DYNAMIC", "deferred", "Unknown dynamic block count", a.Range)
			continue
		}
		if coll.IsNull() || !coll.CanIterateElements() {
			m.add("TFCK_DYNAMIC", "error", "Invalid dynamic collection", a.Range)
			continue
		}
		for it := coll.ElementIterator(); it.Next(); {
			if m.ctx.Err() != nil {
				return
			}
			m.budget--
			if m.budget < 0 {
				vals[name] = cty.DynamicVal
				m.add("TFCK_LIMIT", "deferred", "Dynamic expansion exceeds budget", a.Range)
				break
			}
			k, v := it.Element()
			item := cty.ObjectVal(bindings{"key": k, "value": v}).WithMarks(marks)
			inner := iteratorScope(scope, iter, item)
			if iter == "each" && m.current != nil {
				outer := m.current.eachType
				m.current.eachType = cty.NilType
				add(name, contents[0].Body, inner)
				m.current.eachType = outer
			} else {
				add(name, contents[0].Body, inner)
			}
		}
	}
	for k, list := range grouped {
		// An unknown sibling or truncated expansion makes the entire count unknown.
		if existing := vals[k]; existing == cty.NilVal || existing.IsKnown() {
			vals[k] = cty.TupleVal(list)
		}
	}
}
func (m *module) resource(key string, b *hcl.Block, attrs hcl.Attributes, scope bindings, instance int) cty.Value {
	name := b.Labels[0]
	if b.Type == "data" {
		name = "data." + name
	}
	t := m.Provider.Type(name)
	vals := bindings{}
	for _, k := range sorted(attrs) {
		switch k {
		case "count", "for_each", "depends_on", "provider", "lifecycle":
			continue
		}
		a := attrs[k]
		if !identifier(k) {
			m.add("TFCK_NAME", "error", "Invalid resource attribute identifier", a.NameRange)
			continue
		}
		v := m.eval(a.Expr, scope)
		m.checkResourceCoercion(t, k, a.Expr, v)
		if m.Trace {
			node := m.node(m.prefix+key+"."+k, m.Provider.MarkSensitive(name, k, v), a.Expr.Range(), sorted(m.current.deps))
			node.Kind = "assignment"
			node.Instance = instance
			node.Virtual = m.possible > 0
			m.report.Nodes = append(m.report.Nodes, node)
		}
		vals[k] = v
	}
	m.nested(b.Body, scope, vals)
	for _, l := range blocks(b.Body, "lifecycle") {
		m.conditions(l.Body, "postcondition", bindings{"self": cty.DynamicVal})
	}
	diagnostics := m.Provider.Validate(m.ctx, name, vals)
	m.checkValidation(name, attrs, vals, diagnostics)
	for _, d := range diagnostics {
		r := b.DefRange
		var rel []hcl.Range
		if a := attrs[strings.Split(d.Attribute, ".")[0]]; a != nil {
			r = a.Expr.Range()
			if origin, via, ok := m.origin(a.Expr, scope); ok {
				rel = append([]hcl.Range{r}, via...)
				r = origin
			}
		}
		m.ruleSource = name
		m.addDetails(d.Details, d.Code, d.Severity, d.Message, r, rel...)
		m.ruleSource = ""
	}
	if t.IsObjectType() {
		for k, typ := range t.AttributeTypes() {
			if v, ok := vals[k]; ok {
				vals[k] = m.Provider.ResultValue(name, k, v)
			} else {
				vals[k] = cty.UnknownVal(typ)
			}
			vals[k] = m.Provider.MarkSensitive(name, k, vals[k])
		}
	} else {
		m.add("TFCK_SCHEMA", "deferred", "Provider schema unavailable", b.DefRange)
		return cty.DynamicVal
	}
	return cty.ObjectVal(vals)
}
