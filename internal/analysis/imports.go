package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func (m *module) checkImport(b *hcl.Block) {
	a := attributes(b.Body)
	id, identity := a["id"], a["identity"]
	if (id == nil) == (identity == nil) {
		r := b.DefRange
		if identity != nil {
			r = identity.NameRange
		}
		m.addDetails(provider.Details{Expected: "exactly one of id or identity"}, "TFCK_IMPORT", "error", "Import requires either id or identity, but not both", r)
		return
	}
	if a["to"] == nil {
		m.stateAddress(b, nil, "to", "TFCK_IMPORT", nil)
		return
	}
	// A root import can target a resource in any loaded child module. Import
	// blocks inside modules do nothing before Terraform 1.16, so a missing
	// target there is only a warning.
	if m.parent != nil {
		if a["for_each"] != nil {
			return
		}
		to := m.stateAddress(b, a["to"], "to", "TFCK_IMPORT", nil)
		if to == nil || to.moduleOnly() {
			return
		}
		if _, d, uncertain := m.lookupAddress(to, true, true); d == nil && !uncertain {
			m.addDetails(provider.Details{Expected: "declared managed resource", Actual: "no declaration"}, "TFCK_IMPORT", "warning",
				"Configuration for import target does not exist, which Terraform 1.16 and later reject", a["to"].Expr.Range())
		}
		return
	}
	if each := a["for_each"]; each != nil {
		v := m.eval(each.Expr, nil)
		raw, marks := v.Unmark()
		if v.HasMark("ephemeral") {
			m.addDetails(provider.Details{Expected: "non-ephemeral import collection"}, "TFCK_IMPORT", "error", "Import for_each cannot use an ephemeral value", each.Expr.Range())
			return
		}
		if raw.IsNull() {
			return // A null import collection contributes no instances.
		}
		if raw.Type() != cty.DynamicPseudoType && !raw.CanIterateElements() {
			m.addDetails(provider.Details{Expected: "collection", Actual: diagnosticType(v)}, "TFCK_IMPORT", "error", "Invalid import for_each", each.Expr.Range())
			return
		}
		if !raw.IsWhollyKnown() {
			m.add("TFCK_SCOPE", "deferred", "Import for_each needs plan-known keys and values", each.Expr.Range())
			if !raw.IsKnown() || raw.Type().IsSetType() {
				key, val := dynamicElement(raw.Type())
				if raw.Type().IsTupleType() {
					key = cty.UnknownVal(cty.Number)
				}
				m.possible++
				m.importInstance(b, a, eachBindings(key, val.WithMarks(marks)))
				m.possible--
				return
			}
		}
		for it := raw.ElementIterator(); it.Next(); {
			if m.ctx.Err() != nil {
				return
			}
			if m.budget <= 0 {
				m.add("TFCK_SCOPE", "deferred", "Import for_each exceeded the expansion budget", each.Expr.Range())
				return
			}
			m.budget--
			key, val := it.Element()
			m.importInstance(b, a, eachBindings(key, val.WithMarks(marks)))
		}
		return
	}
	m.importInstance(b, a, bindings{})
}

func eachBindings(key, value cty.Value) bindings {
	return bindings{"each": cty.ObjectVal(bindings{"key": key, "value": value})}
}

func (m *module) importInstance(b *hcl.Block, attrs hcl.Attributes, scope bindings) {
	a := m.stateAddress(b, attrs["to"], "to", "TFCK_IMPORT", scope)
	if a == nil {
		return
	}
	r := attrs["to"].Expr.Range()
	if a.moduleOnly() || strings.HasPrefix(a.last().name, "data.") || strings.HasPrefix(a.last().name, "ephemeral.") {
		m.addDetails(provider.Details{Expected: "managed resource instance"}, "TFCK_IMPORT", "error", "Invalid import target", r)
		return
	}
	if attrs["for_each"] == nil {
		identity := a.identity()
		if prev, ok := m.importTargets[identity]; ok {
			m.add("TFCK_IMPORT", "error", "A resource can have only one import block", r, prev)
			return
		}
		if m.importTargets == nil {
			m.importTargets = map[string]hcl.Range{}
		}
		m.importTargets[identity] = r
	}
	owner, d, uncertain := m.lookupAddress(a, true, true)
	if uncertain {
		m.add("TFCK_SCOPE", "deferred", "Import target could not be checked because its module is unavailable", r)
	} else if d == nil {
		msg := "Configuration for import target does not exist"
		if len(a) == 1 && attrs["for_each"] == nil && a.last().key == cty.NilVal {
			msg += "; terraform plan requires a declaration without -generate-config-out"
		}
		m.addDetails(provider.Details{Expected: "declared managed resource", Actual: "no declaration", Suggestion: "Declare the import target."}, "TFCK_IMPORT", "error", msg, r)
	} else {
		if _, instance, unknown := m.lookupAddress(a, false, false); unknown {
			m.add("TFCK_SCOPE", "deferred", "Import target instance could not be checked because its instance keys are unknown", r)
		} else if instance == nil {
			m.addDetails(provider.Details{Expected: "existing instance with matching count or for_each keys", Suggestion: "Use a configured instance address."}, "TFCK_IMPORT", "error", "Configuration for import target instance does not exist", r, d.pos)
		}
	}
	if id := attrs["id"]; id != nil {
		v := m.eval(id.Expr, scope)
		str, err := convert.Convert(v, cty.String)
		if err != nil || str.IsNull() || str.IsKnown() && str.RawEquals(cty.StringVal("").WithMarks(str.Marks())) {
			m.addDetails(provider.Details{Expected: "non-empty string", Actual: provider.Display(v)}, "TFCK_IMPORT", "error", "Invalid import id argument", id.Expr.Range())
		} else if !str.IsKnown() {
			m.add("TFCK_SCOPE", "deferred", "Import id is unknown", id.Expr.Range())
		} else if d != nil && !str.IsMarked() {
			m.checkImportID(owner, d, a, str.AsString(), id.Expr.Range())
		}
		return
	}
	identity := attrs["identity"]
	v := m.eval(identity.Expr, scope)
	t := v.Type()
	if v.IsNull() || t != cty.DynamicPseudoType && !t.IsObjectType() && !t.IsMapType() {
		m.addDetails(provider.Details{Expected: "non-null identity object", Actual: diagnosticType(v)}, "TFCK_IMPORT", "error", "Invalid import identity argument", identity.Expr.Range())
		return
	}
	if d != nil && !d.deferred {
		resourceAttrs := attributes(d.block.Body)
		resource := provider.ResourceKey(owner.resourceProvider(d.block.Labels[0], resourceAttrs["provider"]), d.block.Labels[0])
		if want := m.Provider.IdentityType(resource); want != cty.NilType {
			if _, err := convert.Convert(v, want); err != nil {
				details := provider.Details{Expected: provider.TypeName(want), Actual: diagnosticType(v)}
				m.addDetails(details, "TFCK_IMPORT", "error", "Import identity does not match the provider identity schema", identity.Expr.Range())
			}
			return
		}
	}
	m.add("TFCK_SCOPE", "deferred", "Import identity schema is unavailable", identity.Expr.Range())
}

// checkImportID looks for an ID used twice. Its format and the existence of the
// object are not checked: a provider may call its service to answer.
func (m *module) checkImportID(owner *module, d *decl, a stateAddress, id string, r hcl.Range) {
	typ := d.block.Labels[0]
	attrs := attributes(d.block.Body)
	resource := provider.ResourceKey(owner.resourceProvider(typ, attrs["provider"]), typ)
	// One ID can name different objects in two provider configurations.
	if attrs["provider"] != nil || len(a) != 1 {
		return
	}
	if m.importIDs == nil {
		m.importIDs = map[[2]string]importedObject{}
	}
	key := [2]string{resource, id}
	prev, ok := m.importIDs[key]
	if ok && prev.address != a.identity() {
		m.add("TFCK_IMPORT", "warning", "Another import gives the same object to a second resource", r, prev.at)
	} else if !ok {
		m.importIDs[key] = importedObject{a.identity(), r}
	}
}

type importedObject struct {
	address string
	at      hcl.Range
}
