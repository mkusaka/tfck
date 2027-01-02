package analysis

import (
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// Bound expression and reference work, including cycles and repeated aliases.
type expansionWalk struct {
	steps int
	data  int // Depth of data sources whose arguments are being walked.
}

var expansionWalkBudget = expansionWalk{steps: 1024}

type expansionScope map[string]func(hcl.Traversal, bool) expansionDependency

func (w *expansionWalk) step() bool {
	w.steps--
	return w.steps >= 0
}

func nonnegativeInteger(v cty.Value) bool {
	if v.Type() != cty.Number || v.IsNull() || !v.IsKnown() || v.IsMarked() {
		return false
	}
	n := v.AsBigFloat()
	return n.Sign() >= 0 && n.IsInt()
}

func (w *expansionWalk) count(m *module, e hcl.Expression, v cty.Value) bool {
	if v.Type() == cty.Number && v.Range().DefinitelyNotNull() {
		lo, loInclusive := v.Range().NumberLowerBound()
		hi, hiInclusive := v.Range().NumberUpperBound()
		if loInclusive && hiInclusive && lo.RawEquals(hi) && nonnegativeInteger(lo) {
			return true
		}
	}
	return w.integer(m, e)
}

func (w *expansionWalk) integer(m *module, e hcl.Expression) bool {
	if !w.step() {
		return false
	}
	proven := func(e hcl.Expression) bool { return w.integer(m, e) }
	switch x := e.(type) {
	case *hclsyntax.LiteralValueExpr:
		return nonnegativeInteger(x.Val)
	case *hclsyntax.ParenthesesExpr:
		return proven(x.Expression)
	case *hclsyntax.ConditionalExpr:
		return proven(x.TrueResult) && proven(x.FalseResult)
	case *hclsyntax.BinaryOpExpr:
		return (x.Op == hclsyntax.OpAdd || x.Op == hclsyntax.OpMultiply) && proven(x.LHS) && proven(x.RHS)
	case *hclsyntax.FunctionCallExpr:
		if x.ExpandFinal || len(x.Args) == 0 {
			return false
		}
		switch strings.TrimPrefix(x.Name, "core::") {
		case "length":
			return len(x.Args) == 1
		case "max", "min":
			for _, a := range x.Args {
				if !proven(a) {
					return false
				}
			}
			return true
		}
	case *hclsyntax.ScopeTraversalExpr:
		if len(x.Traversal) != 2 {
			return false
		}
		root := x.Traversal.RootName()
		d := m.items[attrPath(e)]
		if d == nil || !d.done || d.invalid || d.active {
			return false
		}
		switch root {
		case "local":
			return nonnegativeInteger(d.val) || proven(d.expr)
		case "var":
			if nonnegativeInteger(d.val) {
				return true
			}
			if m.parent != nil && d.origin == "assignment" && d.val.Type() == cty.Number {
				arg := m.inputs[traversalName(x.Traversal[1])]
				return w.integer(m.parent, arg.expr)
			}
		}
	}
	return false
}

// keys observes collection shape, not payloads. A set's shape depends on its
// elements, as does a comprehension's shape on its filter and key expression.
func (w *expansionWalk) expr(m *module, e hcl.Expression, path hcl.Traversal, keys bool, scope expansionScope) expansionDependency {
	if e == nil || !w.step() || m.ctx.Err() != nil {
		return expansionUnknown
	}
	walk := func(e hcl.Expression, path hcl.Traversal, keys bool) expansionDependency {
		return w.expr(m, e, path, keys, scope)
	}
	value := func(e hcl.Expression) expansionDependency { return walk(e, nil, false) }
	values := func(es []hclsyntax.Expression, keys bool) expansionDependency {
		dep := expansionPlan
		for _, e := range es {
			dep = max(dep, walk(e, nil, keys))
		}
		return dep
	}
	switch x := e.(type) {
	case *hclsyntax.LiteralValueExpr:
		return expansionPlan
	case *hclsyntax.ScopeTraversalExpr:
		return w.ref(m, x.Traversal, path, keys, scope)
	case *hclsyntax.RelativeTraversalExpr:
		return walk(x.Source, joinTraversal(x.Traversal, path), keys)
	case *hclsyntax.IndexExpr:
		var key cty.Value
		if lit := literal(x.Key); lit != nil {
			key = lit.Val
		}
		return max(value(x.Key), walk(x.Collection, append(hcl.Traversal{hcl.TraverseIndex{Key: key}}, path...), keys))
	case *hclsyntax.ParenthesesExpr:
		return walk(x.Expression, path, keys)
	case *hclsyntax.TemplateWrapExpr:
		return walk(x.Wrapped, path, keys)
	case *hclsyntax.TemplateExpr:
		return values(x.Parts, false)
	case *hclsyntax.ObjectConsKeyExpr:
		if hcl.ExprAsKeyword(x) != "" {
			return expansionPlan
		}
		return value(x.Wrapped)
	case *hclsyntax.UnaryOpExpr:
		return value(x.Val)
	case *hclsyntax.BinaryOpExpr:
		if x.Op == hclsyntax.OpLogicalAnd || x.Op == hclsyntax.OpLogicalOr {
			for _, operand := range []hcl.Expression{x.LHS, x.RHS} {
				if v := constantBool(m, operand, scope); v != cty.NilVal && v.True() == (x.Op == hclsyntax.OpLogicalOr) {
					return expansionPlan
				}
			}
		}
		return max(value(x.LHS), value(x.RHS))
	case *hclsyntax.ConditionalExpr:
		if v := constantBool(m, x.Condition, scope); v != cty.NilVal {
			if v.True() {
				return walk(x.TrueResult, path, keys)
			}
			return walk(x.FalseResult, path, keys)
		}
		return max(value(x.Condition), walk(x.TrueResult, path, keys), walk(x.FalseResult, path, keys))
	case *hclsyntax.TupleConsExpr:
		if len(path) == 0 {
			if keys {
				return expansionPlan
			}
			return values(x.Exprs, false)
		}
		if ix, ok := path[0].(hcl.TraverseIndex); ok {
			if nonnegativeInteger(ix.Key) {
				i, acc := ix.Key.AsBigFloat().Int64()
				if acc == 0 && i < int64(len(x.Exprs)) {
					return walk(x.Exprs[i], path[1:], keys)
				}
			}
			if ix.Key == cty.NilVal || ix.Key == cty.DynamicVal {
				dep := expansionPlan
				for _, item := range x.Exprs {
					dep = max(dep, walk(item, path[1:], keys))
				}
				return dep
			}
		}
	case *hclsyntax.ObjectConsExpr:
		if len(path) > 0 && autoSplat(path[0]) {
			return walk(x, path[1:], keys)
		}
		dep := expansionPlan
		for _, item := range slices.Backward(x.Items) { // The last of equal keys wins.
			if len(path) > 0 {
				want := traversalName(path[0])
				if want != "" {
					got, ds := item.KeyExpr.Value(nil)
					if ds.HasErrors() {
						return expansionUnknown
					}
					if got.RawEquals(cty.StringVal(want)) {
						return walk(item.ValueExpr, path[1:], keys)
					}
					continue
				}
				dep = max(dep, value(item.KeyExpr), walk(item.ValueExpr, path[1:], keys))
			} else {
				dep = max(dep, value(item.KeyExpr))
				if !keys {
					dep = max(dep, value(item.ValueExpr))
				}
			}
		}
		if len(path) > 0 && traversalName(path[0]) != "" {
			return expansionUnknown
		}
		return dep
	case *hclsyntax.ForExpr:
		dep := walk(x.CollExpr, nil, true)
		inner := make(expansionScope, len(scope)+2)
		maps.Copy(inner, scope)
		if x.KeyVar != "" {
			collKeys := dep
			inner[x.KeyVar] = func(hcl.Traversal, bool) expansionDependency { return collKeys }
		}
		inner[x.ValVar] = func(tail hcl.Traversal, keys bool) expansionDependency {
			return walk(x.CollExpr, elementPath(tail), keys)
		}
		if v := constantBool(m, x.CondExpr, inner); v != cty.NilVal && v.False() {
			return expansionPlan
		}
		for _, part := range []hcl.Expression{x.CondExpr, x.KeyExpr} {
			if part != nil {
				dep = max(dep, w.expr(m, part, nil, false, inner))
			}
		}
		if len(path) > 0 {
			if x.Group {
				return expansionUnknown
			}
			return max(dep, w.expr(m, x.ValExpr, path[1:], keys, inner))
		}
		if !keys {
			dep = max(dep, w.expr(m, x.ValExpr, nil, false, inner))
		}
		return dep
	case *hclsyntax.SplatExpr:
		dep := walk(x.Source, nil, true)
		if len(path) == 0 && keys {
			return dep
		}
		var tail hcl.Traversal
		if len(path) > 0 {
			tail = path[1:]
		}
		if x.Each != x.Item {
			rel, ok := x.Each.(*hclsyntax.RelativeTraversalExpr)
			if !ok || rel.Source != x.Item {
				return expansionUnknown
			}
			tail = joinTraversal(rel.Traversal, tail)
		}
		return max(dep, walk(x.Source, append(hcl.Traversal{hcl.TraverseIndex{Key: cty.DynamicVal}}, tail...), len(path) > 0 && keys))
	case *hclsyntax.FunctionCallExpr:
		name := strings.TrimPrefix(x.Name, "core::")
		switch name {
		case "timestamp", "uuid", "bcrypt", "plantimestamp":
			return expansionUnknown
		}
		if !x.ExpandFinal && len(x.Args) == 1 {
			switch name {
			case "keys", "length":
				return walk(x.Args[0], nil, true)
			case "toset":
				return value(x.Args[0])
			case "tomap", "tolist", "sensitive", "nonsensitive":
				return walk(x.Args[0], path, keys)
			case "values":
				if len(path) > 0 {
					return walk(x.Args[0], elementPath(path[1:]), keys)
				}
				return walk(x.Args[0], nil, keys)
			}
		}
		if !x.ExpandFinal && len(x.Args) > 0 {
			first := x.Args[0]
			switch name {
			case "sort", "reverse", "slice", "formatlist": // As long as the lists, with unknown elements.
				if len(path) == 0 && keys {
					lists := x.Args
					dep := expansionPlan
					switch name {
					case "slice":
						lists, dep = x.Args[:1], values(x.Args[1:], false)
					case "formatlist":
						lists, dep = x.Args[1:], value(first)
						if dep == expansionApply {
							dep = expansionPlan // Only the texts depend on it.
						}
					}
					return max(dep, values(lists, true))
				}
			case "one":
				return walk(first, elementPath(path), keys)
			case "element":
				if lit := literal(x.Args[len(x.Args)-1]); len(x.Args) == 2 && lit != nil {
					return walk(first, append(hcl.Traversal{hcl.TraverseIndex{Key: lit.Val}}, path...), keys)
				}
			case "lookup":
				if key := constantText(x.Args[min(1, len(x.Args)-1)]); len(x.Args) > 1 && key != "" {
					if dep := walk(first, append(hcl.Traversal{hcl.TraverseIndex{Key: cty.StringVal(key)}}, path...), keys); dep == expansionApply {
						return dep
					}
				}
			case "try", "can", "coalesce": // Whether the first one counts is not known either.
				if dep := value(first); dep == expansionApply {
					return dep
				}
			}
			if wholeResult[name] || name == "flatten" && !keys && len(path) == 0 || (name == "sort" || name == "reverse" || name == "slice" || name == "formatlist") && !keys {
				return values(x.Args, false)
			}
		}
		if !x.ExpandFinal && len(path) == 0 {
			switch name {
			case "merge", "concat":
				return values(x.Args, keys)
			case "min", "max", "tonumber", "tostring", "tobool":
				return values(x.Args, false)
			}
		}
		// An opaque call with input-only arguments is still input-only.
		if values(x.Args, false) == expansionPlan {
			return expansionPlan
		}
	default:
		if tr, ds := hcl.AbsTraversalForExpr(e); !ds.HasErrors() {
			return w.ref(m, tr, path, keys, scope)
		}
	}
	return expansionUnknown
}

// wholeResult lists functions whose result is unknown as a whole, including its
// length, if any part of an argument is. Checked with terraform plan.
var wholeResult = map[string]bool{
	"abs": true, "base64decode": true, "base64encode": true, "base64gzip": true, "base64sha256": true, "base64sha512": true, "basename": true,
	"ceil": true, "chomp": true, "cidrhost": true, "cidrnetmask": true, "cidrsubnet": true, "compact": true, "dirname": true, "distinct": true,
	"endswith": true, "floor": true, "format": true, "formatdate": true, "indent": true, "join": true, "jsondecode": true, "jsonencode": true,
	"lower": true, "matchkeys": true, "md5": true, "parseint": true, "regex": true, "regexall": true, "replace": true, "setintersection": true,
	"setsubtract": true, "setunion": true, "sha1": true, "sha256": true, "sha512": true, "split": true, "startswith": true, "strcontains": true,
	"strrev": true, "substr": true, "title": true, "trim": true, "trimprefix": true, "trimspace": true, "trimsuffix": true, "upper": true,
	"urlencode": true, "uuidv5": true, "yamldecode": true, "yamlencode": true,
}

func constantText(e hcl.Expression) string {
	if v, ds := e.Value(nil); !ds.HasErrors() && v.Type() == cty.String && v.IsKnown() && !v.IsNull() {
		return v.AsString()
	}
	return ""
}

func joinTraversal(a, b hcl.Traversal) hcl.Traversal {
	if len(b) == 0 {
		return a
	}
	return append(append(hcl.Traversal{}, a...), b...)
}

func elementPath(tail hcl.Traversal) hcl.Traversal {
	return append(hcl.Traversal{hcl.TraverseIndex{}}, tail...)
}

// A splat may wrap a single object in a tuple instead of iterating it.
func autoSplat(step hcl.Traverser) bool {
	ix, ok := step.(hcl.TraverseIndex)
	return ok && ix.Key == cty.DynamicVal
}

func traversalName(step hcl.Traverser) string {
	switch x := step.(type) {
	case hcl.TraverseAttr:
		return x.Name
	case hcl.TraverseIndex:
		if x.Key.Type() == cty.String && x.Key.IsKnown() && !x.Key.IsNull() {
			return x.Key.AsString()
		}
	}
	return ""
}

func constantBool(m *module, e hcl.Expression, scope expansionScope) cty.Value {
	if x, ok := e.(*hclsyntax.LiteralValueExpr); ok && x.Val.Type() == cty.Bool && !x.Val.IsNull() {
		return x.Val
	}
	if tr, ok := e.(*hclsyntax.ScopeTraversalExpr); ok && len(tr.Traversal) == 2 && scope[tr.Traversal.RootName()] == nil {
		if d := m.items[attrPath(e)]; d != nil && d.done && !d.invalid && d.val.Type() == cty.Bool && d.val.IsKnown() && !d.val.IsNull() && !d.val.IsMarked() {
			return d.val
		}
	}
	return cty.NilVal
}

func (w *expansionWalk) ref(m *module, tr, path hcl.Traversal, keys bool, scope expansionScope) expansionDependency {
	root := tr.RootName()
	if bound := scope[root]; bound != nil {
		return bound(joinTraversal(tr[1:], path), keys)
	}
	if root == "path" || root == "terraform" {
		return expansionPlan
	}
	if root == "data" {
		return w.dataSource(m, tr)
	}
	if len(tr) < 2 || root == "ephemeral" {
		return expansionUnknown
	}
	name := traversalName(tr[1])
	d := m.items[root+"."+name]
	if d == nil || d.invalid || d.active {
		return expansionUnknown
	}
	tail := joinTraversal(tr[2:], path)
	switch root {
	case "var":
		if m.parent != nil {
			if arg, ok := m.inputs[name]; ok {
				return w.expr(m.parent, arg.expr, tail, keys, w.iteration(m.parent, m.attributesOf(m.caller.block.Body)))
			}
		}
		return expansionPlan
	case "local":
		if d.expr == nil && d.done {
			return expansionPlan // Cached literal.
		}
		return w.expr(m, d.expr, tail, keys, nil)
	}
	if d.deferred || d.block == nil || w.data > 0 && d.block.Type == "resource" {
		return expansionUnknown
	}
	attrs := m.attributesOf(d.block.Body)
	dep := expansionPlan
	meta := attrs["for_each"]
	if meta == nil {
		meta = attrs["count"]
	}
	var index cty.Value
	if meta != nil {
		dep = w.expr(m, meta.Expr, nil, meta == attrs["for_each"], nil)
		if len(tail) == 0 && keys {
			return dep
		}
		if len(tail) == 0 {
			return expansionUnknown
		}
		ix, ok := tail[0].(hcl.TraverseIndex)
		if !ok {
			return expansionUnknown
		}
		index = ix.Key
		tail = tail[1:]
	} else if len(tail) > 0 && autoSplat(tail[0]) {
		tail = tail[1:]
	}
	if len(tail) == 0 {
		if keys && d.block.Type == "resource" {
			return dep // An instance's attribute names do not depend on its values.
		}
		return expansionUnknown
	}
	field := traversalName(tail[0])
	if root == "module" {
		call := m.calls[name]
		if call == nil || len(call.instances) == 0 {
			return expansionUnknown
		}
		children, shape := call.instances, call.shape
		if index != cty.NilVal && index.IsKnown() && shape.IsKnown() {
			slot, ds := hcl.Index(shape, index, nil)
			if ds.HasErrors() || slot.IsMarked() || slot.Type() != cty.Number {
				return expansionUnknown
			}
			i, _ := slot.AsBigFloat().Int64()
			children = children[i : i+1]
		}
		for _, child := range children {
			out := child.items["output."+field]
			if out == nil || out.invalid || out.active {
				return expansionUnknown
			}
			a := m.attributesOf(out.block.Body)["value"]
			if a == nil {
				return expansionUnknown
			}
			dep = max(dep, w.expr(child, a.Expr, tail[1:], keys, nil))
			if dep == expansionUnknown {
				break
			}
		}
		return dep
	} else if d.block.Type == "resource" && field != "" {
		if a := attrs[field]; a != nil {
			return max(dep, w.expr(m, a.Expr, tail[1:], keys, w.iteration(m, attrs)))
		}
		resource := provider.ResourceKey(m.resourceProvider(root, attrs["provider"]), root)
		if m.Provider.Computed(resource, field) && !m.Provider.KnownInPlan(resource, field) {
			if keys && len(tail) == 1 {
				t := m.Provider.Type(resource).AttributeType(field)
				if t.IsObjectType() || t.IsTupleType() {
					return dep
				}
			}
			return max(dep, expansionApply)
		}
	}
	return expansionUnknown
}

// dataSource reports whether Terraform reads a data source during planning. It waits
// for apply if an argument refers to a managed resource, even to a value known
// during planning, or if depends_on applies to it, also through a module call.
func (w *expansionWalk) dataSource(m *module, tr hcl.Traversal) expansionDependency {
	if len(tr) < 3 {
		return expansionUnknown
	}
	d := m.items["data."+traversalName(tr[1])+"."+traversalName(tr[2])]
	if d == nil || d.deferred || d.invalid || d.active || d.block == nil {
		return expansionUnknown
	}
	for p := m; p.parent != nil; p = p.parent {
		if p.caller == nil || m.attributesOf(p.caller.block.Body)["depends_on"] != nil {
			return expansionUnknown
		}
	}
	body, ok := d.block.Body.(*hclsyntax.Body)
	if !ok || body.Attributes["depends_on"] != nil {
		return expansionUnknown
	}
	w.data++
	defer func() { w.data-- }()
	scope := w.iteration(m, m.attributesOf(body))
	var known func(*hclsyntax.Body) bool
	known = func(body *hclsyntax.Body) bool {
		for name, a := range body.Attributes {
			if name != "provider" && w.expr(m, a.Expr, nil, false, scope) != expansionPlan {
				return false
			}
		}
		for _, b := range body.Blocks {
			if b.Type != "lifecycle" {
				if !known(b.Body) {
					return false
				}
				continue
			}
			for _, c := range b.Body.Blocks { // A precondition can delay the read as well.
				if c.Type == "precondition" && !known(c.Body) {
					return false
				}
			}
		}
		return true
	}
	if known(body) {
		return expansionPlan
	}
	return expansionUnknown
}

func (w *expansionWalk) iteration(m *module, attrs hcl.Attributes) expansionScope {
	if a := attrs["for_each"]; a != nil {
		return expansionScope{"each": func(path hcl.Traversal, keys bool) expansionDependency {
			if len(path) > 0 {
				switch traversalName(path[0]) {
				case "key":
					return w.expr(m, a.Expr, nil, true, nil)
				case "value":
					return w.expr(m, a.Expr, elementPath(path[1:]), keys, nil)
				}
			}
			return expansionUnknown
		}}
	}
	if a := attrs["count"]; a != nil {
		return expansionScope{"count": func(hcl.Traversal, bool) expansionDependency {
			return w.expr(m, a.Expr, nil, false, nil)
		}}
	}
	return nil
}

// Recognize projections of collection keys even when cty cannot represent
// non-null elements in a collection of unknown size.
func expansionNonNullElements(m *module, e hcl.Expression, depth int) bool {
	if depth > 24 {
		return false
	}
	switch x := unparen(e).(type) {
	case *hclsyntax.ScopeTraversalExpr:
		if path := attrPath(x); strings.HasPrefix(path, "local.") {
			if d := m.items[path]; d != nil && d.done && !d.invalid {
				return expansionNonNullElements(m, d.expr, depth+1)
			}
		}
	case *hclsyntax.FunctionCallExpr:
		if !x.ExpandFinal && len(x.Args) == 1 {
			switch strings.TrimPrefix(x.Name, "core::") {
			case "keys":
				return true
			case "toset", "tolist":
				return expansionNonNullElements(m, x.Args[0], depth+1)
			}
		}
	case *hclsyntax.ForExpr:
		tr, ok := unparen(x.ValExpr).(*hclsyntax.ScopeTraversalExpr)
		if x.KeyExpr == nil && x.KeyVar != "" && ok && len(tr.Traversal) == 1 && tr.Traversal.RootName() == x.KeyVar && x.KeyVar != x.ValVar {
			t := m.exactType(x.CollExpr, nil, 0)
			if d := m.items[attrPath(x.CollExpr)]; d != nil && d.done && !d.invalid {
				t = d.val.Type()
			}
			return t.IsMapType() || t.IsListType() || t.IsObjectType() || t.IsTupleType()
		}
	}
	return false
}

func (m *module) applyKeys(message string, r hcl.Range) {
	m.possible++
	m.add("TFCK_APPLY_KEYS", "warning", message, r)
	m.possible--
}

// alwaysMapping reports whether an expression gives a map or an object, or fails,
// whatever the type of its inputs is. Keys that are computed here do not count:
// they can be null or sensitive.
func (m *module) alwaysMapping(e hcl.Expression, depth int) bool {
	if depth > 24 {
		return false
	}
	switch x := unparen(e).(type) {
	case *hclsyntax.ObjectConsExpr:
		return !slices.ContainsFunc(x.Items, func(item hclsyntax.ObjectConsItem) bool {
			key, ok := item.KeyExpr.(*hclsyntax.ObjectConsKeyExpr)
			return !ok || hcl.ExprAsKeyword(key.Wrapped) == "" && literal(key.Wrapped) == nil || key.ForceNonLiteral
		})
	case *hclsyntax.ForExpr:
		return x.KeyExpr != nil && x.KeyVar != "" && attrPath(x.KeyExpr) == x.KeyVar
	case *hclsyntax.ConditionalExpr:
		return m.alwaysMapping(x.TrueResult, depth+1) && m.alwaysMapping(x.FalseResult, depth+1)
	case *hclsyntax.FunctionCallExpr:
		name := strings.TrimPrefix(x.Name, "core::")
		return name == "merge" || name == "tomap"
	case *hclsyntax.ScopeTraversalExpr:
		d := m.items[referenceKey(x.Traversal)]
		return d != nil && d.expr != nil && len(x.Traversal) == 2 && m.alwaysMapping(d.expr, depth+1)
	}
	return false
}
