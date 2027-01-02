package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

type bindings map[string]cty.Value

func attributes(body hcl.Body) hcl.Attributes {
	a, _ := body.JustAttributes()
	return a
}
func blocks(body hcl.Body, name string) hcl.Blocks {
	c, _, _ := body.PartialContent(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: name}}})
	if c == nil {
		return nil
	}
	return c.Blocks
}
func (m *module) context(e hcl.Expression, vars bindings) *hcl.EvalContext {
	ctx := m.base.NewChild()
	ctx.Variables = map[string]cty.Value{}
	roots := map[string]map[string]cty.Value{}
	namespaced := map[string]map[string]bindings{}
	var calls map[string][]hcl.Traversal
	var projected map[hcl.Range]hcl.Traversal
	syntax := m.syntaxOf(e)
	for _, tr := range syntax.variables {
		root := tr.RootName()
		if _, ok := vars[root]; ok || len(tr) < 2 || root == "terraform" || root == "path" {
			continue
		}
		a, ok := tr[1].(hcl.TraverseAttr)
		if !ok {
			continue
		}
		key := referenceKey(tr)
		v := cty.DynamicVal
		if key != "" {
			if scoped, ok := vars[key]; ok {
				v = scoped
			} else if m.items[key] == nil {
				m.undeclared(key, tr.SourceRange())
			} else if root == "module" {
				if calls == nil {
					calls = map[string][]hcl.Traversal{}
				}
				path := tr[2:]
				if len(path) == 0 {
					if projected == nil {
						projected = indexedTraversals(e)
					}
					path = projected[tr.SourceRange()]
				}
				calls[a.Name] = append(calls[a.Name], path)
			} else {
				v = m.resolve(key)
			}
		}
		if (root == "data" || root == "ephemeral") && key != "" {
			n := tr[2].(hcl.TraverseAttr)
			if namespaced[root] == nil {
				namespaced[root] = map[string]bindings{}
			}
			if namespaced[root][a.Name] == nil {
				namespaced[root][a.Name] = bindings{}
			}
			namespaced[root][a.Name][n.Name] = v
			continue
		}
		if roots[root] == nil {
			roots[root] = bindings{}
		}
		if key != "" {
			roots[root][a.Name] = v
		}
	}
	for _, name := range sorted(calls) {
		key := "module." + name
		roots["module"][name] = m.moduleValue(key, m.items[key], calls[name], e)
	}
	for k, v := range roots {
		ctx.Variables[k] = cty.ObjectVal(v)
	}
	for root, group := range namespaced {
		d := bindings{}
		for k, v := range group {
			d[k] = cty.ObjectVal(v)
		}
		ctx.Variables[root] = cty.ObjectVal(d)
	}
	for k, v := range vars {
		if !strings.Contains(k, ".") {
			ctx.Variables[k] = v
		}
	}
	if syntax.providerCalls {
		m.providerFunctions(e, ctx)
	}
	return ctx
}

// Variables reports only the base traversal of a dynamic index or splat.
// Recover the projection without needing to evaluate the key or iterator.
func indexedTraversals(e hcl.Expression) map[hcl.Range]hcl.Traversal {
	paths := map[hcl.Range]hcl.Traversal{}
	if native, ok := e.(hclsyntax.Expression); ok {
		add := func(source hcl.Expression, key cty.Value, tail hcl.Traversal) {
			if tr, ok := unparen(source).(*hclsyntax.ScopeTraversalExpr); ok {
				r := tr.Range()
				if _, ext := paths[r]; !ext {
					paths[r] = append(hcl.Traversal{hcl.TraverseIndex{Key: key}}, tail...)
				}
			}
		}
		hclsyntax.VisitAll(native, func(n hclsyntax.Node) hcl.Diagnostics {
			switch x := n.(type) {
			case *hclsyntax.RelativeTraversalExpr:
				if index, ok := unparen(x.Source).(*hclsyntax.IndexExpr); ok {
					add(index.Collection, cty.NilVal, x.Traversal)
				}
			case *hclsyntax.IndexExpr:
				add(x.Collection, cty.NilVal, nil)
			case *hclsyntax.SplatExpr:
				var tail hcl.Traversal
				if rel, ok := x.Each.(*hclsyntax.RelativeTraversalExpr); ok && rel.Source == x.Item {
					tail = rel.Traversal
				}
				add(x.Source, cty.DynamicVal, tail)
			}
			return nil
		})
	}
	return paths
}

func (m *module) eval(e hcl.Expression, vars bindings) (result cty.Value) {
	defer func() {
		if recover() != nil {
			m.add("TFCK_EVAL", "deferred", "Expression evaluation unavailable", e.Range())
			result = cty.DynamicVal
		}
		if len(m.ignores) > 0 && len(m.ignores[e.Range().Filename]) > 0 && !result.IsWhollyKnown() {
			m.incompleteIgnoreRange(e.Range())
		}
	}()
	if literal, ok := e.(*hclsyntax.LiteralValueExpr); ok {
		return literal.Val
	}
	if m.validating {
		if m.unevaluated > 0 {
			return cty.DynamicVal // Terraform checks only the shape of such a block.
		}
		return m.validationValue(e, vars)
	}
	// A bare variable or local alias has no operation to validate.
	// Resolve it through the normal dependency tracker. Unknown results
	// still need the full fact refinement below.
	if tr, ok := e.(*hclsyntax.ScopeTraversalExpr); ok && len(tr.Traversal) == 2 {
		root := tr.Traversal.RootName()
		if _, shadowed := vars[root]; !shadowed && (root == "local" || root == "var") {
			if a, ok := tr.Traversal[1].(hcl.TraverseAttr); ok {
				key := root + "." + a.Name
				if d := m.items[key]; d != nil && !d.active {
					if v := m.resolve(key); v.IsKnown() {
						return v
					}
				}
			}
		}
	}
	ctx := m.context(e, vars)
	m.checkNullUse(e, ctx)
	if m.assume == nil { // Cases report errors only.
		m.fallback(e, ctx, vars)
		m.checkFlow(e, ctx)
	}
	m.checkObjectKeys(e, ctx)
	v, ds := m.value(e, ctx, vars, 0, true)
	m.checkObjectReferences(e, vars)
	if !ds.HasErrors() {
		m.checkBuiltins(m.syntaxOf(e).variables, vars)
	}
	if ds.HasErrors() {
		m.evalDiags(e, ctx, v, ds, vars, nil)
		return cty.DynamicVal
	}
	if !v.IsKnown() && v.Type() != cty.DynamicPseudoType {
		if call, ok := e.(*hclsyntax.FunctionCallExpr); ok && strings.TrimPrefix(call.Name, "core::") == "can" && v.Type() == cty.Bool {
			u, marks := v.Unmark()
			return u.RefineNotNull().WithMarks(marks)
		}
		if _, ok := e.(*hclsyntax.ScopeTraversalExpr); ok {
			f := m.fact(e, ctx)
			if f.Safe && f.NonNull {
				u, marks := v.Unmark()
				return u.RefineNotNull().WithMarks(marks)
			}
		}
	}
	if !v.IsKnown() && v.Type() == cty.DynamicPseudoType {
		if call, ok := e.(*hclsyntax.FunctionCallExpr); ok && strings.TrimPrefix(call.Name, "core::") == "try" && !call.ExpandFinal && len(call.Args) > 0 {
			f := m.fact(call.Args[0], ctx)
			if f.Safe && f.Type != cty.DynamicPseudoType {
				u, ds := m.value(call.Args[0], ctx, vars, 0, false)
				if !ds.HasErrors() {
					if f.NonNull && !u.IsKnown() && u.Type() != cty.DynamicPseudoType {
						raw, marks := u.Unmark()
						u = raw.RefineNotNull().WithMarks(marks)
					}
					return u.WithMarks(v.Marks())
				}
			}
			if len(call.Args) == 2 {
				if first, ok := call.Args[0].(*hclsyntax.ScopeTraversalExpr); ok {
					// A missing key can still select the fallback. Preserve a type only
					// when both alternatives agree and the second is a safe literal.
					other := m.fact(call.Args[1], ctx)
					if other.Safe && other.Type.IsPrimitiveType() && len(call.Args[1].Variables()) == 0 {
						possible, ds := m.value(first, ctx, vars, 0, false)
						if !ds.HasErrors() && possible.Type().Equals(other.Type) && !possible.IsKnown() {
							// The unknown lookup can select the fallback. Its projected
							// marks are evidence for redaction, not a definite error.
							if marks.HasPayload(v) {
								return cty.UnknownVal(other.Type).WithSameMarks(v)
							}
							return cty.UnknownVal(other.Type).WithMarks(possible.Marks(), v.Marks())
						}
					}
				}
			}
		}
	}
	return m.collectionValue(e, ctx, v, vars, 0, true)
}
func (m *module) valueForMarks(e hcl.Expression, vars bindings) (value cty.Value) {
	defer func() {
		if recover() != nil {
			value = cty.DynamicVal
		}
	}()
	ctx := m.context(e, vars)
	if v, ds := m.value(e, ctx, vars, 0, false); !ds.HasErrors() {
		return v
	}
	return cty.DynamicVal
}

func (m *module) checkObjectKeys(e hcl.Expression, ctx *hcl.EvalContext) {
	e = unparen(e)
	if tuple, ok := e.(*hclsyntax.TupleConsExpr); ok {
		for _, item := range tuple.Exprs {
			m.checkObjectKeys(item, ctx)
		}
		return
	}
	obj, ok := e.(*hclsyntax.ObjectConsExpr)
	if !ok {
		return
	}
	seen := map[string]bool{}
	for _, item := range obj.Items {
		k, ds := item.KeyExpr.Value(ctx)
		if ds.HasErrors() || k.IsMarked() || !k.IsKnown() || k.IsNull() || k.Type() != cty.String {
			continue
		}
		if seen[k.AsString()] {
			m.add("TFCK_DUPLICATE_KEY", m.keySeverity(), "Duplicate object key", item.KeyExpr.Range())
		}
		seen[k.AsString()] = true
		m.checkObjectKeys(item.ValueExpr, ctx)
	}
}
func (m *module) variable(b *hcl.Block, d *decl) cty.Value {
	attrs := m.attributesOf(b.Body)
	typ := cty.DynamicPseudoType
	var defs *typeexpr.Defaults
	if a := attrs["type"]; a != nil {
		switch hcl.ExprAsKeyword(a.Expr) {
		case "list":
			typ = cty.List(cty.DynamicPseudoType)
		case "map":
			typ = cty.Map(cty.DynamicPseudoType)
		default:
			var ds hcl.Diagnostics
			typ, defs, ds = typeexpr.TypeConstraintWithDefaults(a.Expr)
			m.diags(ds)
			if ds.HasErrors() {
				typ = cty.DynamicPseudoType
			}
		}
	}
	flag := func(k string, fallback bool) bool {
		a := attrs[k]
		if a == nil {
			return fallback
		}
		raw, ds := a.Expr.Value(nil)
		if !ds.HasErrors() && !raw.IsNull() && raw.IsKnown() {
			if v, err := convert.Convert(raw, cty.Bool); err == nil {
				return v.True()
			}
		}
		m.add("TFCK_"+strings.ToUpper(k), "error", k+" requires a constant value convertible to bool", a.Expr.Range())
		return fallback
	}
	nullable := flag("nullable", true)
	sensitive, ephemeral := flag("sensitive", false), flag("ephemeral", false)
	if m.constant(attrs["const"], cty.Bool, false) == cty.True && (sensitive || ephemeral) {
		m.add("TFCK_META", "error", "A const variable cannot be sensitive or ephemeral", attrs["const"].Expr.Range())
	}
	d.defaults = defs
	d.optional = typ
	d.exact = typ.WithoutOptionalAttributesDeep()
	d.nonNull = !nullable
	coerce := func(in input, env string) cty.Value {
		v := in.v
		if severity := marks.Status(v, "ephemeral"); !ephemeral && severity != "" {
			m.add("TFCK_EPHEMERAL", severity, "An input receiving an ephemeral value requires ephemeral = true", in.r)
		}
		if v.IsNull() && !nullable {
			msg := "Variable cannot be null"
			if env != "" {
				msg = env + " cannot be null"
			}
			m.add("TFCK_NULL", "error", msg, in.r)
			return cty.UnknownVal(typ).WithSameMarks(v)
		}
		m.checkLiteralExtras(in.expr, typ)
		if defs != nil && !v.IsNull() {
			m.checkOptional(in.expr, defs)
			v = defs.Apply(v)
		}
		out, err := convert.Convert(v, typ)
		if err != nil {
			if env != "" {
				m.add("TFCK_TYPE", "error", env+" does not match type constraint", in.r)
				return cty.UnknownVal(typ)
			}
			details := provider.Details{Expected: provider.TypeName(typ)}
			if !sensitive && !ephemeral {
				details.Actual = diagnosticType(in.v)
			}
			m.addDetails(details, "TFCK_TYPE", "error", "Input does not match type constraint", in.r, b.DefRange)
			_, marks := v.UnmarkDeep()
			return cty.UnknownVal(typ).WithMarks(marks)
		}
		if !v.IsNull() && env == "" {
			m.warnCoercion(in.expr, in.r, v.Type(), out.Type())
		}
		return builtin.NormalizeSetLengths(out)
	}
	v := cty.UnknownVal(typ)
	def := attrs["default"]
	var fallback cty.Value
	if def != nil {
		m.checkObjectKeys(def.Expr, nil)
		val, ds := def.Expr.Value(nil)
		m.diags(ds)
		fallback = coerce(input{val, def.Expr.Range(), def.Expr}, "")
		if !nullable && !val.IsNull() && !ds.HasErrors() && fallback.IsKnown() {
			m.add("TFCK_DEFAULT_NON_NULL", m.styleSeverity(), "This non-nullable input has a default. Omission and explicit null both select it. Remove the default if callers must supply a value.", def.Expr.Range(), attrs["nullable"].Range)
		}
	}
	name := b.Labels[0]
	in, ok := m.argument(name)
	env := ""
	if raw, fromEnv := m.environment[name]; m.parent == nil && fromEnv {
		env = envPrefix + name
		// Terraform 1.15 reads untyped and primitive inputs literally;
		// explicit any and collection/structural constraints read HCL.
		in = input{v: m.environmentValue(env, raw, attrs["type"] == nil || typ.IsPrimitiveType(), typ, b.DefRange), r: b.DefRange}
		m.inputs[name] = in
		ok = true
	}
	if m.parent == nil && m.assume != nil {
		if v, assumed := m.assume.values[name]; assumed {
			in, ok = v, true
		}
	}
	if ok && in.v.IsNull() && def != nil && !fallback.IsNull() && fallback.IsKnown() {
		if nullable {
			m.add("TFCK_OVERRIDE_DEFAULT", m.styleSeverity(), "Explicit null overrides the declared default", in.r, def.Expr.Range())
		} else {
			m.add("TFCK_NULL_DEFAULT", m.styleSeverity(), "Explicit null selects the declared default", in.r, def.Expr.Range())
		}
	}
	d.origin = "symbolic_input"
	if ok || m.Concrete || m.parent != nil {
		switch {
		case useDefault(ok, ok && in.v.IsNull(), nullable, def != nil):
			d.origin = "default"
			if ok {
				d.origin = "default_on_null"
			}
			v = fallback
		case ok:
			d.origin = "assignment"
			v = coerce(in, env)
		default:
			d.origin = "missing"
			m.add("TFCK_REQUIRED", "error", "Missing required input", b.DefRange)
		}
	}
	if !nullable && !v.IsKnown() && v.Type() != cty.DynamicPseudoType {
		raw, marks := v.Unmark()
		v = raw.RefineNotNull().WithMarks(marks)
	}
	if sensitive {
		v = v.Mark("sensitive")
	}
	if ephemeral {
		v = v.Mark("ephemeral")
	}
	d.val = v
	d.done = true
	if d.origin == "symbolic_input" && def != nil && !sensitive && !ephemeral {
		m.checkDefault(b, name, fallback, def.Expr.Range())
	}
	before := m.report.Errors
	m.checkConditions(b.Body, "validation", nil, b.Labels[0])
	if before == m.report.Errors {
		m.acceptedInputs(b, d)
	}
	return d.val
}
func (m *module) outputValue(b *hcl.Block, d *decl) cty.Value {
	a := m.attributesOf(b.Body)
	m.dependsOn(a)
	sensitive := m.constant(a["sensitive"], cty.Bool, false) == cty.True
	ephemeral := m.constant(a["ephemeral"], cty.Bool, false) == cty.True
	if m.parent == nil && ephemeral {
		m.add("TFCK_EPHEMERAL", "error", "Root outputs cannot be declared ephemeral", a["ephemeral"].Expr.Range())
	}
	var typ cty.Type
	var defaults *typeexpr.Defaults
	if x := a["type"]; x != nil {
		var ds hcl.Diagnostics
		typ, defaults, ds = typeexpr.TypeConstraintWithDefaults(x.Expr)
		m.diags(ds)
	}
	v := cty.DynamicVal
	if x := a["value"]; x != nil {
		v = m.eval(x.Expr, nil)
		d.exact = m.exactType(x.Expr, nil, 0)
		if typ != cty.NilType && typ != cty.DynamicPseudoType {
			if defaults != nil {
				v = defaults.Apply(v)
			}
			if converted, err := convert.Convert(v, typ); err == nil {
				v = converted
			} else {
				m.addDetails(provider.Details{Expected: provider.TypeName(typ)}, "TFCK_TYPE", "error", "Output does not match its type constraint", x.Expr.Range())
				_, marks := v.UnmarkDeep()
				v = cty.UnknownVal(typ.WithoutOptionalAttributesDeep()).WithMarks(marks)
			}
			d.exact = typ.WithoutOptionalAttributesDeep()
		}
		if severity := marks.Status(v, "ephemeral"); !ephemeral && severity != "" {
			message := "An output with an ephemeral value requires ephemeral = true"
			if m.parent == nil {
				message = "Root outputs cannot return ephemeral values"
			}
			m.add("TFCK_EPHEMERAL", severity, message, x.Expr.Range())
		}
		if severity := marks.Status(v, "sensitive"); m.parent == nil && !sensitive && severity != "" {
			m.add("TFCK_SENSITIVE", severity, "A root output with a sensitive value requires sensitive = true", x.Expr.Range())
		}
	}
	if sensitive {
		v = v.Mark("sensitive")
	}
	if ephemeral {
		v = v.Mark("ephemeral")
	}
	m.conditions(b.Body, "precondition", nil)
	return v
}

func (m *module) conditions(body hcl.Body, name string, vars bindings) {
	m.checkConditions(body, name, vars, "")
}
func (m *module) checkConditions(body hcl.Body, name string, vars bindings, variable string) {
	for _, b := range m.blocksOf(body, name) {
		attrs := m.attributesOf(b.Body)
		if msg := attrs["error_message"]; msg != nil {
			m.checkReferenceExpr(msg.Expr, vars)
		}
		a := attrs["condition"]
		if a == nil || len(a.Expr.Variables()) == 0 {
			continue // Condition syntax was checked before evaluation.
		}
		before := m.report.Errors
		v, _ := m.pureCondition(a.Expr, vars).Unmark()
		if !v.IsKnown() && name == "validation" && before == m.report.Errors {
			if d := m.items["var."+variable]; d != nil && d.origin == "symbolic_input" && d.exact == cty.Bool {
				v = finiteBoolCondition(a.Expr, variable, d.nonNull)
			}
		}
		if b, err := convert.Convert(v, cty.Bool); err == nil {
			v = b // Terraform accepts "true".
		}
		if t := v.Type(); !v.IsKnown() && t != cty.DynamicPseudoType && t != cty.Bool && convert.GetConversionUnsafe(t, cty.Bool) == nil {
			m.addDetails(provider.Details{Expected: "bool", Actual: provider.TypeName(t)}, "TFCK_CONDITION", "error", "Condition requires a bool", a.Expr.Range())
			continue
		}
		if !v.IsKnown() {
			m.add("TFCK_CONDITION", "deferred", "Condition needs additional inputs", a.Expr.Range())
			continue
		}
		if v.Type() != cty.Bool || v.IsNull() || !v.True() {
			level := "error"
			if name == "assert" && v.Type() == cty.Bool && !v.IsNull() {
				level = "warning" // Terraform goes on only if a check really answers no.
			}
			if in, ok := m.inputs[variable]; variable != "" && ok && referencesInput(a.Expr, variable) {
				m.add("TFCK_CONDITION", level, "Failed "+name, in.r, a.Expr.Range())
			} else {
				m.add("TFCK_CONDITION", level, "Failed "+name, a.Expr.Range())
			}
		}
	}
}

// Enumerate the complete boolean domain, including null when allowed. Only
// pure boolean syntax is replayed; calls, projections, and other inputs are excluded.
func finiteBoolCondition(e hcl.Expression, name string, nonNull bool) cty.Value {
	var pure func(hcl.Expression) bool
	pure = func(e hcl.Expression) bool {
		switch x := unparen(e).(type) {
		case *hclsyntax.LiteralValueExpr:
			return x.Val.IsNull() || x.Val.Type() == cty.Bool
		case *hclsyntax.ScopeTraversalExpr:
			return len(x.Traversal) == 2 && attrPath(x) == "var."+name
		case *hclsyntax.UnaryOpExpr:
			return x.Op == hclsyntax.OpLogicalNot && pure(x.Val)
		case *hclsyntax.BinaryOpExpr:
			switch x.Op {
			case hclsyntax.OpLogicalAnd, hclsyntax.OpLogicalOr, hclsyntax.OpEqual, hclsyntax.OpNotEqual:
				return pure(x.LHS) && pure(x.RHS)
			}
		}
		return false
	}
	if !pure(e) {
		return cty.DynamicVal
	}
	values := []cty.Value{cty.False, cty.True}
	if !nonNull {
		values = append(values, cty.NullVal(cty.Bool))
	}
	var result cty.Value
	for _, value := range values {
		ctx := &hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(bindings{name: value})}}
		v, ds := e.Value(ctx)
		if ds.HasErrors() || !v.IsKnown() || v.IsNull() || v.Type() != cty.Bool || result != cty.NilVal && !result.RawEquals(v) {
			return cty.DynamicVal
		}
		result = v
	}
	return result
}

// Cross-input predicates cannot blame a single assignment.
func referencesInput(expr hcl.Expression, name string) bool {
	refs := expr.Variables()
	for _, ref := range refs {
		if len(ref) < 2 || ref.RootName() != "var" {
			return false
		}
		a, ok := ref[1].(hcl.TraverseAttr)
		if !ok || a.Name != name {
			return false
		}
	}
	return len(refs) > 0
}
