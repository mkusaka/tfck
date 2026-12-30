package analysis

import (
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

var unknownProviderFunction = function.New(&function.Spec{
	VarParam: &function.Parameter{Type: cty.DynamicPseudoType, AllowNull: true, AllowUnknown: true, AllowDynamicType: true},
	Type:     function.StaticReturnType(cty.DynamicPseudoType),
	Impl: func([]cty.Value, cty.Type) (cty.Value, error) {
		return cty.DynamicVal, nil
	},
})

func (m *module) providerFunctions(e hcl.Expression, ctx *hcl.EvalContext) {
	x, ok := e.(hclsyntax.Expression)
	if !ok || len(m.requiredProviders) == 0 {
		return
	}
	hclsyntax.VisitAll(x, func(n hclsyntax.Node) hcl.Diagnostics {
		call, ok := n.(*hclsyntax.FunctionCallExpr)
		if !ok {
			return nil
		}
		name, ok := strings.CutPrefix(call.Name, "provider::")
		if !ok {
			return nil
		}
		provider, fn, ok := strings.Cut(name, "::")
		if _, declared := m.requiredProviders[provider]; ok && declared && identifier(fn) {
			if ctx.Functions == nil {
				ctx.Functions = map[string]function.Function{}
			}
			ctx.Functions[call.Name] = unknownProviderFunction
			m.add("TFCK_SCOPE", "deferred", "Provider function validation unavailable", call.NameRange)
		}
		return nil
	})
}
