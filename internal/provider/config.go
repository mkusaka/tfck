package provider

import (
	"strings"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

const configName = source.Configuration

func ConfigurationKey(address string) string { return ResourceKey(address, configName) }

func configurationDeferred(facts source.Facts, attrs map[string]cty.Value, blocks NestedBlocks) string {
	if !facts.Config {
		return "Provider-specific configuration constraints require live validation."
	}
	var unread []string
	whole := false
	for _, path := range facts.Unread {
		if path == "" {
			whole = true
		} else if configurationSets(attrs, blocks, strings.Split(path, ".")) {
			unread = append(unread, path)
		}
	}
	if len(unread) > 0 {
		return "Unread provider configuration validators for: " + strings.Join(unread, ", ") + "."
	}
	if whole {
		return "Unread provider configuration validators require live validation."
	}
	return ""
}

func configurationSets(attrs map[string]cty.Value, blocks NestedBlocks, path []string) bool {
	name := path[0]
	if group, ok := blocks[name]; ok {
		for _, item := range group.Instances {
			if !item.Sample && (len(path) == 1 || configurationSets(blockAttributes(item.Value), item.Children, path[1:])) {
				return true
			}
		}
		return false
	}
	v := attrs[name]
	if v == cty.NilVal || v.IsNull() {
		return false
	}
	if len(path) == 1 {
		return true
	}
	if !v.IsKnown() {
		return false
	}
	v, _ = v.Unmark()
	if v.Type().IsObjectType() {
		return configurationSets(v.AsValueMap(), nil, path[1:])
	}
	if v.CanIterateElements() {
		for it := v.ElementIterator(); it.Next(); {
			_, item := it.Element()
			item, _ = item.Unmark()
			if item.IsKnown() && !item.IsNull() && item.Type().IsObjectType() && configurationSets(item.AsValueMap(), nil, path[1:]) {
				return true
			}
		}
	}
	return false
}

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
