package analysis

import (
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

type addressStep struct {
	name string
	key  cty.Value // NilVal is unindexed, DynamicVal is an unknown instance key.
}

func instanceKey(scope bindings) cty.Value {
	for _, binding := range []struct{ name, key string }{{"each", "key"}, {"count", "index"}} {
		if v, ok := scope[binding.name]; ok {
			if key := v.GetAttr(binding.key); key.IsKnown() && !key.IsMarked() {
				return key
			}
			return cty.DynamicVal
		}
	}
	return cty.NilVal
}

type stateAddress []addressStep // module calls, followed by at most one resource

func (a stateAddress) last() addressStep { return a[len(a)-1] }
func (a stateAddress) moduleOnly() bool  { return strings.HasPrefix(a.last().name, "module.") }

// Used for comparison only. Instance keys must not appear in findings.
func (a stateAddress) identity() string {
	var b strings.Builder
	for _, s := range a {
		b.WriteString(s.name)
		if s.key != cty.NilVal {
			b.WriteByte('[')
			switch s.key.Type() {
			case cty.String:
				b.WriteString(strconv.Quote(s.key.AsString()))
			case cty.Number:
				b.WriteString(s.key.AsBigFloat().Text('f', 0))
			default:
				b.WriteByte('?')
			}
			b.WriteByte(']')
		}
		b.WriteByte('.')
	}
	return b.String()
}

// HCL's JSON frontend parses the decoded string at the opening quote.
func jsonExpression(e hcl.Expression) (string, hcl.Range, bool) {
	r := e.Range()
	if strings.HasSuffix(r.Filename, ".tf.json") {
		if v, ds := e.Value(nil); !ds.HasErrors() && v.Type() == cty.String && !v.IsNull() && v.IsKnown() {
			r.Start.Byte++
			r.Start.Column++
			return v.AsString(), r, true
		}
	}
	return "", r, false
}

// Static traversals handle native and JSON syntax. Import additionally permits
// evaluated index expressions, but the surrounding address is still syntax.
func (m *module) addressTraversal(e hcl.Expression, scope bindings) hcl.Traversal {
	if tr, ds := hcl.AbsTraversalForExpr(e); !ds.HasErrors() {
		return tr
	}
	if scope != nil {
		if _, native := e.(hclsyntax.Expression); !native {
			if source, r, ok := jsonExpression(e); ok {
				if x, ds := hclsyntax.ParseExpression([]byte(source), r.Filename, r.Start); !ds.HasErrors() {
					e = x
				}
			}
		}
		switch x := unparen(e).(type) {
		case *hclsyntax.IndexExpr:
			if tr := m.addressTraversal(x.Collection, scope); len(tr) > 0 {
				key, ds := x.Key.Value(&hcl.EvalContext{Variables: scope})
				if ds.HasErrors() {
					key = cty.NilVal
				}
				return append(tr, hcl.TraverseIndex{Key: key, SrcRange: x.Key.Range()})
			}
		case *hclsyntax.RelativeTraversalExpr:
			if tr := m.addressTraversal(x.Source, scope); len(tr) > 0 {
				return append(tr, x.Traversal...)
			}
		}
	}
	return nil
}

func parseStateAddress(tr hcl.Traversal) (stateAddress, *hcl.Range) {
	if len(tr) == 0 {
		return nil, nil
	}
	var a stateAddress
	first := tr.RootName()
	at := tr[0].SourceRange()
	// The range includes the dot if a prefix such as resource. was removed.
	bare := at.End.Byte-at.Start.Byte == len(first)
	tr = tr[1:]
	attr := func() string {
		if len(tr) > 0 {
			if s, ok := tr[0].(hcl.TraverseAttr); ok && identifier(s.Name) {
				tr = tr[1:]
				return s.Name
			}
		}
		return ""
	}
	for first != "" {
		var name string
		if first == "module" {
			if x := attr(); x != "" {
				name = "module." + x
			}
		} else {
			prefix := ""
			switch first {
			case "resource":
				first = attr()
			case "data", "ephemeral":
				prefix, first = first+".", attr()
			case "count", "each", "local", "path", "self", "terraform", "var":
				if bare && len(a) == 0 {
					return nil, nil // Reserved. A resource type of this name needs the resource prefix.
				}
			}
			if x := attr(); identifier(first) && x != "" {
				name = prefix + first + "." + x
			}
		}
		if name == "" {
			return nil, nil
		}
		step := addressStep{name: name, key: cty.NilVal}
		if len(tr) > 0 {
			if idx, ok := tr[0].(hcl.TraverseIndex); ok {
				tr = tr[1:]
				step.key = idx.Key
				switch k := idx.Key; {
				case k == cty.NilVal || k.IsMarked() || k.IsNull():
					return nil, &idx.SrcRange
				case k.Type() == cty.Number:
					if k.IsKnown() {
						n, acc := k.AsBigFloat().Int64()
						if acc != 0 || n < 0 {
							return nil, &idx.SrcRange
						}
					}
				case k.Type() != cty.String && k.Type() != cty.DynamicPseudoType:
					return nil, &idx.SrcRange
				}
				if !idx.Key.IsKnown() {
					step.key = cty.DynamicVal
				}
			}
		}
		a = append(a, step)
		if len(tr) == 0 {
			return a, nil
		}
		if first != "module" {
			return nil, nil
		}
		first = attr()
	}
	return nil, nil
}

// lookupAddress returns a matching declaration and its owning module, or
// uncertain if a missing instance or unavailable module prevents a decision.
// Configuration matching ignores all indices; instance matching does not.
func (m *module) lookupAddress(a stateAddress, config, whole bool) (owner *module, found *decl, uncertain bool) {
	step := a[0]
	d := m.items[step.name]
	isModule := strings.HasPrefix(step.name, "module.")
	if d == nil || d.block == nil || isModule != (d.block.Type == "module") || !isModule && d.block.Type != "resource" && d.block.Type != "data" && d.block.Type != "ephemeral" && d.block.Type != "action" {
		return nil, nil, false
	}
	if len(a) == 1 && (config || whole) {
		return m, d, false
	}
	if d.deferred {
		return nil, nil, true
	}
	attrs := m.attributesOf(d.block.Body)
	mode := cty.NilType
	if attrs["count"] != nil {
		mode = cty.Number
	} else if attrs["for_each"] != nil {
		mode = cty.String
	}
	var call *moduleCall
	shape := d.val
	if isModule {
		call = m.calls[strings.TrimPrefix(step.name, "module.")]
		if call != nil {
			shape = call.shape
		}
	}
	key := step.key
	if !config && key != cty.DynamicVal && (key == cty.NilVal && mode != cty.NilType || key != cty.NilVal && key.Type() != mode) {
		return nil, nil, false
	}
	if config {
		if call != nil && len(call.instances) > 0 {
			return call.instances[0].lookupAddress(a[1:], config, whole)
		}
		// No evaluated instance is needed to look at a declaration.
		if child := m.loadChild(d.block, attrs, nil); child != nil {
			return child.lookupAddress(a[1:], config, whole)
		}
		return nil, nil, true
	}
	if key == cty.DynamicVal || shape == cty.NilVal || !shape.IsKnown() {
		if key != cty.NilVal && key.Type() == cty.Number && shape.Type().IsListType() {
			idx, _ := key.AsBigFloat().Int64()
			instances, _ := shape.Unmark()
			lower, upper := instances.Range().LengthLowerBound(), instances.Range().LengthUpperBound()
			if idx >= int64(upper) {
				return nil, nil, false
			}
			if idx < int64(lower) && len(a) == 1 {
				return m, d, false
			}
		}
		if key != cty.NilVal || isModule {
			return nil, nil, true
		}
	} else if key != cty.NilVal {
		if shape.IsMarked() {
			return nil, nil, true
		}
		if !(shape.Type().IsObjectType() || shape.Type().IsTupleType()) {
			return nil, nil, true
		}
		if slot, ds := hcl.Index(shape, key, nil); !ds.HasErrors() {
			shape = slot
		} else {
			return nil, nil, false
		}
	}
	if len(a) == 1 {
		return m, d, false
	}
	if call == nil || shape.Type() != cty.Number || !shape.IsKnown() || shape.IsNull() {
		return nil, nil, true
	}
	i, _ := shape.AsBigFloat().Int64()
	return call.instances[i].lookupAddress(a[1:], config, whole)
}
