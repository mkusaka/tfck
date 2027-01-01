package builtin

import (
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// signum rejects fractions as Terraform does. Newer versions of cty accept them.
var signum = function.New(&function.Spec{
	Params:       []function.Parameter{{Name: "number", Type: cty.Number}},
	Type:         function.StaticReturnType(cty.Number),
	RefineResult: func(b *cty.RefinementBuilder) *cty.RefinementBuilder { return b.NotNull() },
	Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
		n := args[0].AsBigFloat()
		if !n.IsInt() {
			return cty.UnknownVal(cty.Number), function.NewArgErrorf(0, "value must be a whole number")
		}
		return cty.NumberIntVal(int64(n.Sign())), nil
	},
})
