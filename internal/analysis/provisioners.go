package analysis

import (
	"maps"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

var provisionerArgs = map[string]map[string]cty.Type{
	"local-exec":  {"command": cty.String, "working_dir": cty.String, "interpreter": cty.List(cty.String), "environment": cty.Map(cty.String), "quiet": cty.Bool},
	"remote-exec": {"inline": cty.List(cty.String), "script": cty.String, "scripts": cty.List(cty.String)},
	"file":        {"source": cty.String, "content": cty.String, "destination": cty.String},
}

// Terraform validates against the union of SSH and WinRM argument schemas.
var connectionArgs = func() map[string]cty.Type {
	fields := map[string]cty.Type{}
	for name := range strings.FieldsSeq("host type user password timeout script_path target_platform private_key certificate host_key agent_identity proxy_scheme proxy_host proxy_user_name proxy_user_password bastion_host bastion_host_key bastion_user bastion_password bastion_private_key bastion_certificate cacert") {
		fields[name] = cty.String
	}
	for _, name := range []string{"port", "proxy_port", "bastion_port"} {
		fields[name] = cty.Number
	}
	for _, name := range []string{"agent", "https", "insecure", "use_ntlm"} {
		fields[name] = cty.Bool
	}
	return fields
}()

var resourceProvisionerSchema = hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "provisioner", LabelNames: []string{"kind"}}, {Type: "connection"}}}
var provisionerMetaSchema = hcl.BodySchema{
	Attributes: []hcl.AttributeSchema{{Name: "when"}, {Name: "on_failure"}},
	Blocks:     []hcl.BlockHeaderSchema{{Type: "connection"}, {Type: "_"}},
}

// checkProvisioners checks argument names and values. A nil scope means that no
// instance exists: its expressions are never evaluated, only the names count.
func (m *module) checkProvisioners(body hcl.Body, scope bindings) {
	content, _, ds := body.PartialContent(&resourceProvisionerSchema)
	m.diags(ds)
	if content == nil || len(content.Blocks) == 0 {
		return
	}
	var base *hcl.Block
	for _, b := range content.Blocks {
		if b.Type == "connection" {
			base = b
		}
	}
	inner := scope
	for _, b := range content.Blocks {
		if b.Type != "provisioner" {
			continue
		}
		kind := b.Labels[0]
		switch kind {
		case "chef", "habitat", "puppet", "salt-masterless":
			m.add("TFCK_PROVISIONER", "error", "This provisioner was removed from Terraform", b.LabelRanges[0])
			continue
		}
		meta, rest := m.configBody(b.Body, &provisionerMetaSchema)
		if when := meta.Attributes["when"]; when != nil && keywordOf(when.Expr) == "destroy" {
			m.checkDestroyReferences(b.Body)
			if base != nil {
				m.checkDestroyReferences(base.Body)
			}
		}
		var local *hcl.Block
		for _, block := range meta.Blocks {
			if block.Type == "connection" {
				local = block
			}
		}
		if fields := provisionerArgs[kind]; fields != nil {
			attrs, ds := rest.JustAttributes()
			m.diags(ds)
			required := map[string]string{"local-exec": "command", "file": "destination"}[kind]
			values := m.checkBlockArgs(attrs, fields, required, "TFCK_PROVISIONER", b.DefRange, inner)
			switch {
			case inner == nil:
			case kind == "remote-exec":
				m.checkProvisionerAlternatives(values, b.DefRange, "inline", "script", "scripts")
			case kind == "file":
				m.checkProvisionerAlternatives(values, b.DefRange, "source", "content")
			}
		} else {
			if inner != nil {
				m.checkNestedBody(rest, inner)
			}
			m.add("TFCK_SCOPE", "deferred", "Provisioner schema unavailable for this provisioner type", b.DefRange)
		}
		if local != nil || base != nil {
			attrs := hcl.Attributes{}
			var r hcl.Range
			required := "host"
			for _, conn := range []*hcl.Block{base, local} {
				if conn != nil {
					a, ds := conn.Body.JustAttributes()
					m.diags(ds)
					if conn == base && local != nil && a["host"] == nil {
						// Terraform requires host in the base body before merging overrides.
						m.addDetails(provider.Details{Expected: "host (string)"}, "TFCK_CONNECTION", "error", "Missing required argument host", conn.DefRange)
						required = ""
					}
					maps.Copy(attrs, a)
					r = conn.DefRange
				}
			}
			m.checkBlockArgs(attrs, connectionArgs, required, "TFCK_CONNECTION", r, inner)
		}
	}
	if base != nil && inner != nil {
		m.checkNestedBody(base.Body, inner)
	}
}

// keywordOf also accepts the quoted form of older versions.
func keywordOf(e hcl.Expression) string {
	if word := hcl.ExprAsKeyword(e); word != "" {
		return word
	}
	if v, ds := e.Value(nil); !ds.HasErrors() && v.Type() == cty.String && v.IsKnown() && !v.IsNull() {
		return v.AsString()
	}
	return ""
}

// checkDestroyReferences allows what is known without the configuration of
// other objects, since the resource can already be gone from it.
func (m *module) checkDestroyReferences(body hcl.Body) {
	native, ok := body.(*hclsyntax.Body)
	if !ok {
		return
	}
	_ = hclsyntax.VisitAll(native, func(n hclsyntax.Node) hcl.Diagnostics {
		a, ok := n.(*hclsyntax.Attribute)
		if !ok {
			return nil
		}
		for _, tr := range a.Expr.Variables() {
			switch root := tr.RootName(); {
			case root == "destroy" || root == "self" || root == "path" || root == "terraform" || root == "count":
			case root == "each" && len(tr) > 1 && traversalName(tr[1]) == "key":
			case a.Name == "when" || a.Name == "on_failure":
			default:
				m.addDetails(provider.Details{Expected: "self, count.index or each.key"}, "TFCK_PROVISIONER", "error", "A destroy-time provisioner cannot refer to other objects", tr.SourceRange())
			}
		}
		return nil
	})
}

func (m *module) checkBlockArgs(attrs hcl.Attributes, fields map[string]cty.Type, required, code string, r hcl.Range, scope bindings) bindings {
	values := bindings{}
	if required != "" && attrs[required] == nil {
		m.addDetails(provider.Details{Expected: required + " (" + provider.TypeName(fields[required]) + ")"}, code, "error", "Missing required argument "+required, r)
	}
	for _, name := range sorted(attrs) {
		a := attrs[name]
		want, known := fields[name]
		if !known {
			m.addDetails(provider.Names(name, maps.Keys(fields)), code, "error", "Unsupported argument", a.NameRange)
			continue
		}
		if scope == nil {
			// Terraform still checks the type of a constant.
			if v, ds := a.Expr.Value(nil); !ds.HasErrors() {
				m.checkArgType(name, v, want, code, a)
			}
			continue
		}
		v := m.eval(a.Expr, scope)
		values[name] = v
		m.checkArgType(name, v, want, code, a)
	}
	return values
}

func (m *module) checkArgType(name string, v cty.Value, want cty.Type, code string, a *hcl.Attribute) {
	if _, err := convert.Convert(v, want); err != nil {
		m.addDetails(provider.Details{Expected: provider.TypeName(want), Actual: diagnosticType(v)}, code, "error", "Incorrect argument type for "+name, a.Expr.Range())
	}
}

func (m *module) checkProvisionerAlternatives(values bindings, r hcl.Range, names ...string) {
	known, possible := 0, 0
	for _, name := range names {
		if v := values[name]; v != cty.NilVal && !v.IsNull() {
			v, _ = v.Unmark()
			possible++
			if v.IsKnown() || v.Range().DefinitelyNotNull() {
				known++
			}
		}
	}
	details := provider.Details{Expected: "exactly one of " + strings.Join(names, ", ")}
	if known > 1 || possible == 0 {
		m.addDetails(details, "TFCK_PROVISIONER", "error", "Invalid provisioner argument combination", r)
	} else if known != 1 || possible != 1 {
		m.addDetails(details, "TFCK_SCOPE", "deferred", "Provisioner argument combination depends on unknown values", r)
	}
}
