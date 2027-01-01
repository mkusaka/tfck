package provider

import (
	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

const configName = "@provider"

func ConfigurationKey(address string) string { return ResourceKey(address, configName) }

// The function body is not needed for validation or type inference.
func signature(result cty.Type, params []function.Parameter, variadic *function.Parameter) function.Function {
	return function.New(&function.Spec{
		Params: params, VarParam: variadic, Type: function.StaticReturnType(result),
		Impl: func([]cty.Value, cty.Type) (cty.Value, error) { return cty.UnknownVal(result), nil },
	})
}

func compileConfig(raw *tfjson.SchemaBlock, signatures map[string]*tfjson.FunctionSignature) (*block, error) {
	b := &block{}
	if raw != nil {
		var err error
		b, err = compile(raw)
		if err != nil {
			return nil, err
		}
	}
	b.functions = make(map[string]function.Function, len(signatures))
	param := func(p *tfjson.FunctionParameter) *function.Parameter {
		if p == nil || p.Type == cty.NilType {
			return nil
		}
		return &function.Parameter{Name: p.Name, Type: p.Type, AllowNull: p.IsNullable}
	}
	for name, sig := range signatures {
		if sig == nil || sig.ReturnType == cty.NilType {
			return nil, invalidSchema
		}
		var params []function.Parameter
		for _, p := range sig.Parameters {
			v := param(p)
			if v == nil {
				return nil, invalidSchema
			}
			params = append(params, *v)
		}
		variadic := param(sig.VariadicParameter)
		if sig.VariadicParameter != nil && variadic == nil {
			return nil, invalidSchema
		}
		b.functions[name] = signature(sig.ReturnType, params, variadic)
	}
	return b, nil
}

func (r *Registry) Functions(address string) map[string]function.Function {
	if b := r.schema(ConfigurationKey(address)); b != nil {
		return b.functions
	}
	return nil
}

// BlockAt reports whether a path of names leads to a nested block, and whether
// its blocks have a label.
func (r *Registry) BlockAt(resource string, path []string) (block, labeled bool) {
	if r == nil {
		return false, false
	}
	b := r.schema(resource)
	for i, name := range path {
		if b == nil {
			return false, false
		}
		f := b.fields[name]
		if i == len(path)-1 {
			return f.isBlock, f.isBlock && f.mode == "map"
		}
		b = f.nested
	}
	return false, false
}

func (r *Registry) IdentityType(resource string) cty.Type {
	if b := r.schema(resource); b != nil {
		return b.identity
	}
	return cty.NilType
}
