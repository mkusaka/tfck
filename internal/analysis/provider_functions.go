package analysis

import (
	"fmt"
	"maps"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
)

func visitProviderCalls(e hcl.Expression, visit func(*hclsyntax.FunctionCallExpr)) {
	x, native := e.(hclsyntax.Expression)
	if !native {
		if !strings.HasSuffix(e.Range().Filename, ".tf.json") {
			return
		}
		if pairs, ds := hcl.ExprMap(e); !ds.HasErrors() {
			for _, p := range pairs {
				visitProviderCalls(p.Key, visit)
				visitProviderCalls(p.Value, visit)
			}
			return
		}
		if elements, ds := hcl.ExprList(e); !ds.HasErrors() {
			for _, element := range elements {
				visitProviderCalls(element, visit)
			}
			return
		}
		if source, r, ok := jsonExpression(e); ok && strings.Contains(source, "provider") && strings.Contains(source, "::") {
			x, _ = hclsyntax.ParseTemplate([]byte(source), r.Filename, r.Start)
		}
	}
	if x != nil {
		hclsyntax.VisitAll(x, func(n hclsyntax.Node) hcl.Diagnostics {
			if call, ok := n.(*hclsyntax.FunctionCallExpr); ok {
				visit(call)
			}
			return nil
		})
	}
}

// Handle diagnostics after HCL evaluates the call: try, can and inactive
// conditional arms can consume a provider function error in Terraform.
func (m *module) providerFunctionDiagnostic(d *hcl.Diagnostic) bool {
	call, ok := d.Expression.(*hclsyntax.FunctionCallExpr)
	if !ok || d.Subject == nil {
		return false
	}
	namespace, ok := strings.CutPrefix(call.Name, "provider::")
	local, name, split := strings.Cut(namespace, "::")
	if !ok || !split {
		return false
	}
	address, declared := m.requiredProviders[local]
	if !declared {
		return false
	}
	signatures := m.Provider.Functions(address)
	sig, found := signatures[name]
	switch d.Summary {
	case "Call to unknown function":
		if signatures == nil || found {
			return false
		}
		details := provider.Names(name, maps.Keys(signatures))
		if details.Expected == "" {
			details.Expected = "a function declared by the provider"
		}
		m.addDetails(details, "TFCK_FUNCTION", "error", "Unknown provider function "+name, *d.Subject)
	case "Not enough function arguments", "Too many function arguments":
		if !found {
			return false
		}
		details := provider.Details{Expected: fmt.Sprintf("%d arguments", len(sig.Params()))}
		if sig.VarParam() != nil {
			details.Expected = "at least " + details.Expected
		}
		if !call.ExpandFinal {
			details.Actual = fmt.Sprintf("%d arguments", len(call.Args))
		}
		m.addDetails(details, "TFCK_FUNCTION", "error", d.Summary, *d.Subject)
	default:
		return false
	}
	return true
}
