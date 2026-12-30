package builtin

import (
	"strings"

	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
	"github.com/zclconf/go-cty/cty/gocty"
)

// Check the cheap argument constraints without hashing input. Costs below
// the minimum select the default, including negative integers.
func bcryptShape() fn {
	text, cost := arg(str), arg(num)
	text.AllowUnknown, cost.AllowUnknown = true, true
	return function.New(&function.Spec{
		Params: []param{text}, VarParam: &cost, Type: function.StaticReturnType(str),
		Impl: func(a []value, _ typ) (value, error) {
			if len(a) > 2 || (a[0].IsKnown() && len(a[0].AsString()) > 72) {
				return cty.NilVal, invalid
			}
			if len(a) == 2 && a[1].IsKnown() {
				var n int
				if gocty.FromCtyValue(a[1], &n) != nil || n > 31 {
					return cty.NilVal, invalid
				}
			}
			return unknown(a)
		},
	})
}

// Reject malformed envelopes without decoding key material or decrypting.
// Passing these checks does not establish that decryption would succeed.
func rsaShape() fn {
	text := arg(str)
	text.AllowUnknown = true
	return function.New(&function.Spec{
		Params: []param{text, text}, Type: function.StaticReturnType(str),
		Impl: func(a []value, _ typ) (value, error) {
			if a[0].IsKnown() {
				if _, err := b64.DecodeString(a[0].AsString()); err != nil {
					return cty.NilVal, invalid
				}
			}
			if a[1].IsKnown() && !strings.Contains(a[1].AsString(), "-----BEGIN ") {
				return cty.NilVal, invalid
			}
			return cty.UnknownVal(str).RefineNotNull().Mark("sensitive"), nil
		},
	})
}
