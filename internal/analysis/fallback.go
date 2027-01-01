package analysis

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// fallback inspects syntax without evaluating calls, including lazy try/can arguments.
func (m *module) fallback(e hcl.Expression, ctx *hcl.EvalContext, vars bindings) {
	if x, ok := e.(hclsyntax.Expression); ok {
		hclsyntax.Walk(x, &fallbackWalker{module: m, ctx: ctx, types: m.bindingTypes(e, vars)})
	}
}

func (m *module) bindingTypes(expr hcl.Expression, vars bindings) map[string]cty.Type {
	if len(vars) == 0 {
		return nil
	}
	types := make(map[string]cty.Type, len(vars))
	for name := range vars {
		types[name] = cty.DynamicPseudoType
	}
	if m.current == nil {
		return types
	}
	if _, ok := vars["each"]; ok && m.current.eachType != cty.NilType {
		types["each"] = m.current.eachType
	}
	if m.current.block != nil {
		if body, ok := m.current.block.Body.(*hclsyntax.Body); ok && len(body.Blocks) > 0 && body.SrcRange.Filename == expr.Range().Filename {
			// Start outside dynamic scopes: a child iterator cannot shadow a
			// name used in its own collection or in an ancestor's collection.
			lexical := map[string]cty.Type{}
			if each, bound := types["each"]; bound {
				if a := body.Attributes["for_each"]; a != nil && each == cty.DynamicPseudoType {
					each = cty.Object(map[string]cty.Type{"key": cty.String, "value": iteratedType(m.exactType(a.Expr, nil, 0))})
				}
				lexical["each"] = each
			}
			m.dynamicBindingTypes(body, expr.Range().Start, lexical)
			for name, t := range lexical {
				if _, bound := vars[name]; bound {
					types[name] = t
				}
			}
		}
	}
	return types
}

// Recover the lexical iterator chain, using collection declarations rather than
// the shape of one evaluated instance. Iterators are visible only in labels and content.
func (m *module) dynamicBindingTypes(body *hclsyntax.Body, at hcl.Pos, types map[string]cty.Type) {
	for _, b := range body.Blocks {
		if !b.Range().ContainsPos(at) {
			continue
		}
		if b.Type != "dynamic" {
			m.dynamicBindingTypes(b.Body, at, types)
			return
		}
		if len(b.Labels) != 1 {
			return
		}
		attrs := m.attributesOf(b.Body)
		iter := dynamicIterator(b.Labels[0], attrs)
		collection := attrs["for_each"]
		if iter == "" || collection == nil {
			return
		}
		bind := func() {
			key, value := dynamicElement(m.exactType(collection.Expr, types, 0))
			types[iter] = cty.Object(map[string]cty.Type{"key": key.Type(), "value": value.Type()})
		}
		if a := attrs["labels"]; a != nil && a.Expr.Range().ContainsPos(at) {
			bind()
			return
		}
		for _, content := range b.Body.Blocks {
			if content.Type == "content" && content.Range().ContainsPos(at) {
				bind()
				m.dynamicBindingTypes(content.Body, at, types)
				return
			}
		}
		return
	}
}

type fallbackWalker struct {
	*module
	ctx    *hcl.EvalContext
	types  map[string]cty.Type
	loops  []loopTypes
	nested int
	guards []branchGuard
}

type loopTypes struct {
	outer, body map[string]cty.Type
}

func (w *fallbackWalker) staticType(e hcl.Expression) cty.Type {
	return w.exactType(e, w.types, 0)
}

type branchGuard struct {
	owner  *hclsyntax.ConditionalExpr
	branch hclsyntax.Expression
	path   string
	base   facts
	active bool
}

// proof overlays only the guarded branch and direct object children. No
// declaration is mutated, so a sibling expression retains its original facts.
func (w *fallbackWalker) proof(e hcl.Expression) facts {
	f := w.factsAt(e, w.ctx, 0, true)
	if len(w.guards) == 0 {
		return f
	}
	path := attrPath(e)
	for _, guard := range slices.Backward(w.guards) {
		if !guard.active {
			continue
		}
		if path == guard.path {
			f = guard.base
			f.NonNull = true
			f.Null = false
			return f
		}
		if key, ok := strings.CutPrefix(path, guard.path+"."); ok && guard.base.Type.IsObjectType() && guard.base.Type.HasAttribute(key) {
			f = facts{Safe: true, Type: guard.base.Type.AttributeType(key)}
			if defaults := guard.base.defaults; defaults != nil {
				def, ok := defaults.DefaultValues[key]
				f.NonNull = ok && !def.IsNull()
				f.defaults = defaults.Children[key]
			}
			return f
		}
	}
	return f
}

func (w *fallbackWalker) Enter(n hclsyntax.Node) hcl.Diagnostics {
	switch x := n.(type) {
	case *hclsyntax.ForExpr:
		w.loops = append(w.loops, loopTypes{w.types, forTypes(x, w.staticType(x.CollExpr), w.types)})
	case hclsyntax.ChildScope:
		w.types = w.loops[len(w.loops)-1].body
		w.nested++
	case *hclsyntax.FunctionCallExpr:
		w.checkHiddenCall(x)
	case *hclsyntax.ConditionalExpr:
		w.checkConditionalCoercion(x)
	}
	// Existing nullability and fallback proofs do not model scoped bindings.
	if w.nested > 0 {
		return nil
	}
	if i := len(w.guards) - 1; i >= 0 && w.guards[i].branch == n {
		w.guards[i].active = true
	}
	switch x := n.(type) {
	case *hclsyntax.FunctionCallExpr:
		w.checkCall(x)
	case *hclsyntax.ConditionalExpr:
		w.checkNullBranch(x)
	}
	return nil
}
func (w *fallbackWalker) Exit(n hclsyntax.Node) hcl.Diagnostics {
	if i := len(w.guards) - 1; i >= 0 {
		if w.guards[i].owner == n {
			w.guards = w.guards[:i]
		}
	}
	if i := len(w.guards) - 1; i >= 0 && w.guards[i].branch == n {
		w.guards[i].active = false
	}
	switch n.(type) {
	case hclsyntax.ChildScope:
		w.nested--
		w.types = w.loops[len(w.loops)-1].outer
	case *hclsyntax.ForExpr:
		w.loops = w.loops[:len(w.loops)-1]
	}
	return nil
}

func (w *fallbackWalker) checkHiddenCall(x *hclsyntax.FunctionCallExpr) {
	if x.ExpandFinal {
		return
	}
	name := strings.TrimPrefix(x.Name, "core::")
	switch name {
	case "try", "can":
		if name == "can" && len(x.Args) != 1 {
			return
		}
		for _, arg := range x.Args {
			w.checkHiddenTraversal(arg)
		}
	case "lookup":
		if len(x.Args) == 3 {
			if key := literal(unparen(x.Args[1])); key != nil && key.Val.Type() == cty.String && !key.Val.IsNull() {
				w.hiddenAttribute(w.staticType(x.Args[0]), key.Val.AsString(), x.Args[1].Range())
			}
		}
	}
}

func (w *fallbackWalker) checkHiddenTraversal(e hcl.Expression) {
	var t cty.Type
	var tr hcl.Traversal
	switch x := unparen(e).(type) {
	case *hclsyntax.ScopeTraversalExpr:
		t, tr = w.exactRoot(x.Traversal, w.types)
	case *hclsyntax.RelativeTraversalExpr:
		w.checkHiddenTraversal(x.Source)
		t, tr = w.staticType(x.Source), x.Traversal
	case *hclsyntax.IndexExpr:
		w.checkHiddenTraversal(x.Collection)
		if key := literal(unparen(x.Key)); key != nil && key.Val.Type() == cty.String && !key.Val.IsNull() {
			w.hiddenAttribute(w.staticType(x.Collection), key.Val.AsString(), x.Key.Range())
		}
	}
	for _, step := range tr {
		switch a := step.(type) {
		case hcl.TraverseAttr:
			r := a.SrcRange
			r.Start = r.End
			r.Start.Byte -= len(a.Name)
			if w.hiddenAttribute(t, a.Name, r) {
				return
			}
		case hcl.TraverseIndex:
			if a.Key.Type() == cty.String && !a.Key.IsNull() && w.hiddenAttribute(t, a.Key.AsString(), a.SrcRange) {
				return
			}
		}
		t = traversedType(t, hcl.Traversal{step})
		if t == cty.DynamicPseudoType {
			return
		}
	}
}

func (w *fallbackWalker) hiddenAttribute(t cty.Type, key string, r hcl.Range) bool {
	if !t.IsObjectType() || t.HasAttribute(key) {
		return false
	}
	w.addDetails(attributeDetails(t, key), "TFCK_HIDDEN_ATTRIBUTE", "warning", fmt.Sprintf("Attribute %q cannot exist on this object", key), r)
	return true
}

func attributeDetails(t cty.Type, key string) provider.Details {
	d := provider.Names(key, maps.Keys(t.AttributeTypes()))
	d.Actual = key
	return d
}

// dependsOnCaller reports whether another call of this module can pass null or
// an empty value here. What holds for one call says little about the module.
func (w *fallbackWalker) dependsOnCaller(e hcl.Expression, depth int) bool {
	if w.parent == nil {
		return false
	}
	return slices.ContainsFunc(e.Variables(), func(tr hcl.Traversal) bool {
		d := w.items[referenceKey(tr)]
		switch {
		case d == nil:
			return false
		case tr.RootName() == "var":
			return !d.nonNull || d.val == cty.NilVal || d.val.Type() == cty.String
		}
		return tr.RootName() == "local" && (depth > 24 || w.dependsOnCaller(d.expr, depth+1))
	})
}

func (w *fallbackWalker) checkCall(x *hclsyntax.FunctionCallExpr) {
	args := x.Args
	if x.ExpandFinal || len(args) == 0 {
		return
	}
	name := strings.TrimPrefix(x.Name, "core::")
	switch name {
	case "try":
		if len(args) == 1 {
			w.add("TFCK_TRY", "warning", "try has only one argument and cannot recover from an error", x.Range())
			return
		}
		for i, a := range args[:len(args)-1] {
			f := w.proof(a)
			if !f.Safe {
				continue
			}
			message := "Later try arguments are unreachable because this expression cannot fail"
			if f.Null {
				message = "try returns null here. A null result does not select the fallback"
			} else if !f.NonNull {
				message = "This expression cannot fail. try returns even a null result without using the fallback"
			}
			w.add("TFCK_TRY", "warning", message, args[i+1].Range(), a.Range())
			return
		}
	case "can":
		if len(args) != 1 {
			return
		}
		if w.totalLookup(args[0]) {
			w.add("TFCK_CAN", "warning", "lookup supplies a default for missing keys. can cannot test membership here", x.Range())
			return
		}
		f := w.proof(args[0])
		if f.Safe {
			message := "can succeeds whenever this expression resolves"
			if !f.NonNull {
				message = "can succeeds even for null. Compare the value with null to test presence"
			}
			w.add("TFCK_CAN", "warning", message, x.Range())
		}
	case "coalesce":
		if len(args) < 2 {
			return
		}
		first := w.proof(args[0])
		if first.Safe && emptyFallbacks(args[1:]) {
			w.add("TFCK_COALESCE", "warning", "coalesce skips null and empty strings. These arguments cannot supply a fallback", args[1].Range(), args[0].Range())
			return
		}
		if w.dependsOnCaller(args[0], 0) || !first.Safe || !first.NonNull || !first.Type.IsPrimitiveType() || first.Type == cty.String && !first.NonEmpty {
			return
		}
		// Even an unselected argument can affect the unified return type or fail.
		for _, a := range args[1:] {
			f := w.proof(a)
			if !f.Safe || !first.Type.Equals(f.Type) {
				return
			}
		}
		w.add("TFCK_COALESCE", "warning", "The first value always wins. Later arguments are still evaluated", args[1].Range(), args[0].Range())
	case "coalescelist":
		// Lists can be empty at runtime. Only tuple shapes establish a length.
		winner := -1
		for i, a := range args {
			f := w.proof(a)
			if !f.Safe || !f.NonNull || !f.Type.IsTupleType() && !f.Type.IsListType() {
				return
			}
			if winner < 0 {
				if !f.Type.IsTupleType() {
					return
				}
				if f.Type.Length() > 0 {
					winner = i
				}
			}
		}
		if winner < 0 {
			return
		}
		if winner > 0 {
			w.add("TFCK_COALESCELIST", "warning", "An empty tuple is skipped before the nonempty result", args[0].Range(), args[winner].Range())
		}
		if winner+1 < len(args) {
			w.add("TFCK_COALESCELIST", "warning", "A nonempty tuple already supplies the result. Later arguments are still evaluated", args[winner+1].Range(), args[winner].Range())
		}
	case "lookup":
		if len(args) != 3 {
			return
		}
		source := w.proof(args[0])
		keyExpr, ok := args[1].(*hclsyntax.TemplateExpr)
		if !ok || !keyExpr.IsStringLiteral() {
			return
		}
		key, ds := keyExpr.Value(nil)
		if !source.Safe || !source.NonNull || !source.Type.IsObjectType() || ds.HasErrors() || key.Type() != cty.String || !key.IsKnown() || key.IsNull() || key.IsMarked() {
			return
		}
		attr := key.AsString()
		if !source.Type.HasAttribute(attr) || !w.proof(args[2]).Safe {
			return
		}
		declared, optional := w.declaredKey(args[0], attr)
		if !declared {
			return
		}
		message := "The object declares this key. lookup returns its value even when null"
		if optional {
			message = "Input conversion supplies the optional key. lookup returns its value even when null"
		}
		w.add("TFCK_LOOKUP", "warning", message, args[2].Range(), args[0].Range())
	case "tostring", "tonumber", "tobool", "toset", "tolist", "tomap":
		if len(args) != 1 {
			return
		}
		f := w.proof(args[0])
		if !f.Safe {
			return
		}
		t := f.Type
		if name == "tostring" && t == cty.String || name == "tonumber" && t == cty.Number || name == "tobool" && t == cty.Bool ||
			name == "toset" && t.IsSetType() || name == "tolist" && t.IsListType() || name == "tomap" && t.IsMapType() {
			d := w.addDetails(provider.Details{}, "TFCK_CONVERSION", "warning", "The expression already has the requested type", x.Range())
			if d != nil && w.FixSources {
				d.IdentityConversion = w.identityConversion(args[0], t)
			}
		}
	}
}

// Collection conversion can lift marks from children to the whole result.
// A declared list/map/set type does not rule out marked or unknown children.
func (w *fallbackWalker) identityConversion(e hclsyntax.Expression, t cty.Type) bool {
	if x := literal(unparen(e)); x != nil {
		return t.IsPrimitiveType() && t.Equals(x.Val.Type())
	}
	r, ok := unparen(e).(*hclsyntax.ScopeTraversalExpr)
	if !ok || r.Traversal.RootName() != "local" || len(r.Traversal) != 2 || w.types["local"] != cty.NilType || !t.IsCollectionType() || t.HasDynamicTypes() {
		return false
	}
	d := w.items[referenceKey(r.Traversal)]
	if d == nil || !d.done || d.invalid || d.val == cty.NilVal || !d.val.IsWhollyKnown() || d.val.ContainsMarked() || !t.Equals(d.val.Type()) {
		return false
	}
	call, ok := unparen(d.expr).(*hclsyntax.FunctionCallExpr)
	if !ok || call.ExpandFinal || len(call.Args) != 1 {
		return false
	}
	switch strings.TrimPrefix(call.Name, "core::") {
	case "tolist", "toset", "tomap":
	default:
		return false
	}
	switch arg := unparen(call.Args[0]).(type) {
	case *hclsyntax.TupleConsExpr:
		return !slices.ContainsFunc(arg.Exprs, func(e hclsyntax.Expression) bool { return literal(unparen(e)) == nil })
	case *hclsyntax.ObjectConsExpr:
		return !slices.ContainsFunc(arg.Items, func(item hclsyntax.ObjectConsItem) bool {
			_, ok := staticObjectKey(item.KeyExpr.(*hclsyntax.ObjectConsKeyExpr))
			return !ok || literal(unparen(item.ValueExpr)) == nil
		})
	}
	return false
}

// Optionality is erased from cty runtime types by conversion. Recover it for
// direct input variables. For indirect objects rely only on literal keys.
func (w *fallbackWalker) declaredKey(e hcl.Expression, key string) (declared, optional bool) {
	if _, ok := e.(*hclsyntax.ObjectConsExpr); ok {
		return true, false
	}
	path := attrPath(e)
	if !strings.HasPrefix(path, "var.") {
		return false, false
	}
	d := w.items[path]
	if d == nil || d.deferred || d.block == nil {
		return false, false
	}
	a := attributes(d.block.Body)["type"]
	if a == nil {
		return false, false
	}
	t, _, ds := typeexpr.TypeConstraintWithDefaults(a.Expr)
	if ds.HasErrors() || !t.IsObjectType() || !t.HasAttribute(key) {
		return false, false
	}
	return true, t.AttributeOptional(key)
}

func (w *fallbackWalker) checkNullBranch(x *hclsyntax.ConditionalExpr) {
	cond := unparen(x.Condition)
	op, ok := cond.(*hclsyntax.BinaryOpExpr)
	if !ok || op.Op != hclsyntax.OpEqual && op.Op != hclsyntax.OpNotEqual {
		return
	}
	side, other := op.LHS, op.RHS
	isNull := func(e hclsyntax.Expression) bool {
		literal, ok := e.(*hclsyntax.LiteralValueExpr)
		return ok && literal.Val.IsNull()
	}
	if isNull(side) {
		side, other = other, side
	}
	if !isNull(other) {
		return
	}
	f := w.proof(side)
	if !f.Safe {
		return
	}
	path := attrPath(side)
	if path != "" && !f.Null && !f.NonNull {
		branch := x.TrueResult
		if op.Op == hclsyntax.OpEqual {
			branch = x.FalseResult
		}
		w.guards = append(w.guards, branchGuard{owner: x, branch: branch, path: path, base: f})
	}
	if w.Concrete || w.parent != nil || len(w.inputs) > 0 {
		// A selected variable default can change on the next invocation.
		d := w.items[path]
		if d == nil || !d.nonNull {
			return
		}
	}
	if !f.NonNull && !f.Null {
		return
	}
	unreachable := x.TrueResult
	if f.Null == (op.Op == hclsyntax.OpEqual) {
		unreachable = x.FalseResult
	}
	w.add("TFCK_NULL_BRANCH", "warning", "The null test cannot select this branch", unreachable.Range(), cond.Range())
}

// A default prevents a missing-key error only after all eager arguments
// succeed and the default is assignable to the map element type.
func (w *fallbackWalker) totalLookup(e hclsyntax.Expression) bool {
	call, ok := e.(*hclsyntax.FunctionCallExpr)
	if !ok || strings.TrimPrefix(call.Name, "core::") != "lookup" || call.ExpandFinal || len(call.Args) != 3 {
		return false
	}
	source := w.proof(call.Args[0])
	if !source.Safe || !source.NonNull || !source.Type.IsMapType() {
		return false
	}
	key := w.proof(call.Args[1])
	if !key.Safe || !key.NonNull || key.Type != cty.String {
		return false
	}
	def := w.proof(call.Args[2])
	return def.Safe && (def.Type.Equals(source.Type.ElementType()) || def.Null && def.Type == cty.DynamicPseudoType)
}

func emptyFallbacks(args []hclsyntax.Expression) bool {
	for _, a := range args {
		switch x := a.(type) {
		case *hclsyntax.LiteralValueExpr:
			if !x.Val.IsNull() {
				return false
			}
		case *hclsyntax.TemplateExpr:
			if !x.IsStringLiteral() {
				return false
			}
			v, ds := x.Value(nil)
			if ds.HasErrors() || !v.RawEquals(cty.StringVal("")) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
