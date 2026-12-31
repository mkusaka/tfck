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
	if len(m.requiredProviders) == 0 {
		return
	}
	var expanded []hcl.Expression
	visitProviderCalls(e, func(call *hclsyntax.FunctionCallExpr) {
		name, ok := strings.CutPrefix(call.Name, "provider::")
		if !ok {
			return
		}
		local, fn, ok := strings.Cut(name, "::")
		address, declared := m.requiredProviders[local]
		if !ok || !declared || !identifier(fn) {
			return
		}
		if ctx.Functions == nil {
			ctx.Functions = map[string]function.Function{}
		}
		signatures := m.Provider.Functions(address)
		sig, found := signatures[fn]
		switch {
		case signatures == nil:
			m.add("TFCK_SCOPE", "deferred", "Provider function signatures are unavailable without a schema for the required provider", call.NameRange)
			ctx.Functions[call.Name] = unknownProviderFunction
		case found:
			ctx.Functions[call.Name] = sig
			if call.ExpandFinal && len(call.Args) > 0 {
				expanded = append(expanded, call.Args[len(call.Args)-1])
			}
		}
	})
	for _, expr := range expanded {
		if v := diagnosticValue(expr, ctx); v != cty.NilVal && !v.IsKnown() && (v.CanIterateElements() || v.Type() == cty.DynamicPseudoType) {
			m.add("TFCK_SCOPE", "deferred", "Provider function arguments cannot be checked until the expanded argument count is known", expr.Range())
		}
	}
}
