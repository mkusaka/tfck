// Package provider checks Terraform configurations without reading state.
// RPC is disabled until the caller explicitly attaches a trusted executable.
package provider

import (
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"os"
	"slices"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

type Registry struct {
	types      map[string]*block
	provenance map[string]source
	blocked    map[string]string
	rules      map[string]map[string][]Constraint
	clients    []*connection
}

type Diagnostic struct {
	Code, Severity, Attribute, Message string
	Details
	topLevel bool
}

type block struct {
	fields    map[string]field
	sensitive bool
	required  []string
	ty        cty.Type
	rpc       func(context.Context, string, cty.Value, cty.Type) []Diagnostic
}

type field struct {
	ty                                                           cty.Type
	required, computed, readOnly, deprecated, isBlock, sensitive bool
	mode                                                         string
	nested                                                       *block
	min, max                                                     uint64
}

var invalidSchema = errors.New("invalid or ambiguous provider schema")

// Decode the underlying representation in a single pass, then run the same
// version validation as ProviderSchemas.UnmarshalJSON. Large snapshots repeat
// short type descriptions thousands of times. Bound reuse to this document
// and leave all type interpretation to cty.
func decodeSchemas(data []byte) (*tfjson.ProviderSchemas, error) {
	type document tfjson.ProviderSchemas
	var schema tfjson.ProviderSchemas
	cache := make(map[string]cty.Type)
	types := jsonv2.UnmarshalFunc(func(raw []byte, ty *cty.Type) error {
		if len(raw) > 64 {
			return ty.UnmarshalJSON(raw)
		}
		if known, ok := cache[string(raw)]; ok {
			*ty = known
			return nil
		}
		if err := ty.UnmarshalJSON(raw); err != nil {
			return err
		}
		if len(cache) < 128 {
			cache[string(raw)] = *ty
		}
		return nil
	})
	err := jsonv2.Unmarshal(data, (*document)(&schema), json.DefaultOptionsV1(), jsonv2.WithUnmarshalers(types))
	if err != nil || schema.Validate() != nil || schema.Schemas == nil {
		return nil, invalidSchema
	}
	return &schema, nil
}

func Load(schemaPath, catalogPath string) (*Registry, error) {
	r := &Registry{types: make(map[string]*block)}
	if schemaPath != "" {
		b, err := os.ReadFile(schemaPath)
		if err != nil {
			return nil, invalidSchema
		}
		schema, err := decodeSchemas(b)
		if err != nil {
			return nil, err
		}
		for _, p := range schema.Schemas {
			if p == nil {
				return nil, invalidSchema
			}
			for prefix, group := range map[string]map[string]*tfjson.Schema{"": p.ResourceSchemas, "data.": p.DataSourceSchemas, "ephemeral.": p.EphemeralResourceSchemas} {
				for name, s := range group {
					if s == nil || name == "" || r.types[prefix+name] != nil {
						return nil, invalidSchema
					}
					typ, err := compile(s.Block)
					if err != nil {
						return nil, err
					}
					r.types[prefix+name] = typ
				}
			}
		}
	}
	for name, attrs := range map[string]map[string]*tfjson.SchemaAttribute{
		"terraform_data": {
			"id":               {AttributeType: cty.String, Computed: true},
			"input":            {AttributeType: cty.DynamicPseudoType, Optional: true},
			"output":           {AttributeType: cty.DynamicPseudoType, Computed: true},
			"triggers_replace": {AttributeType: cty.DynamicPseudoType, Optional: true},
		},
		"data.terraform_remote_state": {
			"backend":   {AttributeType: cty.String, Required: true},
			"config":    {AttributeType: cty.DynamicPseudoType, Optional: true},
			"defaults":  {AttributeType: cty.DynamicPseudoType, Optional: true},
			"outputs":   {AttributeType: cty.DynamicPseudoType, Computed: true},
			"workspace": {AttributeType: cty.String, Optional: true},
		},
	} {
		if r.types[name] == nil {
			r.types[name], _ = compile(&tfjson.SchemaBlock{Attributes: attrs})
		}
	}
	if catalogPath != "" {
		if err := r.loadCatalog(catalogPath); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func compile(s *tfjson.SchemaBlock) (*block, error) {
	if s == nil {
		return nil, invalidSchema
	}
	b := &block{fields: make(map[string]field, len(s.Attributes)+len(s.NestedBlocks))}
	types := make(map[string]cty.Type, len(s.Attributes)+len(s.NestedBlocks))
	for name, a := range s.Attributes {
		if a == nil || name == "" {
			return nil, invalidSchema
		}
		f := field{ty: a.AttributeType, required: a.Required, computed: a.Computed, readOnly: a.Computed && !a.Optional, deprecated: a.Deprecated, sensitive: a.Sensitive || a.WriteOnly}
		if n := a.AttributeNestedType; n != nil {
			if err := f.nest(&tfjson.SchemaBlock{Attributes: n.Attributes}, n.NestingMode, n.MinItems, n.MaxItems); err != nil {
				return nil, err
			}
		}
		if f.ty == cty.NilType {
			return nil, invalidSchema
		}
		types[name], b.fields[name] = f.ty, f
	}
	for name, n := range s.NestedBlocks {
		if n == nil || name == "" || types[name] != cty.NilType {
			return nil, invalidSchema
		}
		f := field{isBlock: true}
		if err := f.nest(n.Block, n.NestingMode, n.MinItems, n.MaxItems); err != nil {
			return nil, err
		}
		types[name], b.fields[name] = f.ty, f
	}
	for name, f := range b.fields {
		if f.sensitive || f.nested != nil && f.nested.sensitive {
			b.sensitive = true
		}
		if f.required || f.min > 0 {
			b.required = append(b.required, name)
		}
	}
	b.ty = cty.Object(types)
	return b, nil
}

func (f *field) nest(s *tfjson.SchemaBlock, mode tfjson.SchemaNestingMode, min, max uint64) error {
	b, err := compile(s)
	if err != nil {
		return err
	}
	f.nested, f.mode, f.min, f.max = b, string(mode), min, max
	switch f.mode {
	case "single", "group":
		f.ty = b.ty
	case "list":
		f.ty = cty.List(b.ty)
	case "set":
		f.ty = cty.Set(b.ty)
	case "map":
		f.ty = cty.Map(b.ty)
	default:
		return invalidSchema
	}
	return nil
}

func (r *Registry) Type(resource string) cty.Type {
	if b := r.types[resource]; b != nil {
		return b.ty
	}
	return cty.DynamicPseudoType
}

// Computed reports whether the provider can supply an omitted attribute.
func (r *Registry) Computed(resource, attribute string) bool {
	b := r.types[resource]
	return b != nil && b.fields[attribute].computed
}

func (r *Registry) Validate(ctx context.Context, resource string, attrs map[string]cty.Value) []Diagnostic {
	var ds diagnostics
	if b := r.types[resource]; b != nil {
		ds = b.validate(ctx, resource, attrs)
	}
	if reason := r.blocked[resource]; reason != "" {
		ds = append(ds, Diagnostic{Code: "TFCK-V011", Severity: "deferred", Message: reason})
	}
	for name, rules := range r.rules[resource] {
		for _, rule := range rules {
			rule.check(name, attrs, &ds)
		}
	}
	slices.SortFunc(ds, func(a, b Diagnostic) int {
		return cmp.Or(cmp.Compare(a.Attribute, b.Attribute), cmp.Compare(a.Code, b.Code), cmp.Compare(a.Severity, b.Severity), cmp.Compare(a.Message, b.Message))
	})
	// Keep exact-path evidence when collapsing identical redacted diagnostics.
	n := 0
	for _, d := range ds {
		if n > 0 {
			prev := &ds[n-1]
			same := *prev
			same.topLevel = d.topLevel
			if same == d {
				prev.topLevel = prev.topLevel || d.topLevel
				continue
			}
		}
		ds[n] = d
		n++
	}
	return ds[:n]
}

func (b *block) validate(ctx context.Context, resource string, attrs map[string]cty.Value) diagnostics {
	var ds diagnostics
	config := b.normalize("", attrs, &ds, b.rpc != nil)
	if b.rpc != nil && !slices.ContainsFunc(ds, func(d Diagnostic) bool { return d.Severity == "error" }) {
		ds = append(ds, b.rpc(ctx, resource, config, b.ty)...)
	}
	return ds
}

type diagnostics []Diagnostic

func (ds *diagnostics) fail(code, name, message string) {
	*ds = append(*ds, Diagnostic{Code: code, Severity: "error", Attribute: name, Message: message})
}

func (ds *diagnostics) deferCheck(name string) {
	*ds = append(*ds, Diagnostic{Code: "TFCK-V008", Severity: "deferred", Attribute: name, Message: "A provider constraint depends on an unknown value."})
}

func (b *block) normalize(prefix string, attrs map[string]cty.Value, ds *diagnostics, materialize bool) cty.Value {
	// Sparse configurations are common with broad provider schemas. Offline
	// checks only need supplied values plus fields with a presence constraint.
	for name, v := range attrs {
		f, ok := b.fields[name]
		if !ok {
			ds.fail("TFCK-V001", prefix+name, "Unsupported provider argument or block.")
		} else if !materialize && v != cty.NilVal && !v.IsNull() {
			f.validate(prefix+name, v, ds)
		}
	}
	for _, name := range b.required {
		if v := attrs[name]; v == cty.NilVal || v.IsNull() {
			ds.fail("TFCK-V002", prefix+name, "Required provider argument or block is missing.")
		}
	}
	if !materialize {
		return cty.NilVal
	}
	out := make(map[string]cty.Value, len(b.fields))
	for name, f := range b.fields {
		v := attrs[name]
		if v == cty.NilVal || v.IsNull() {
			out[name] = f.empty()
		} else {
			out[name] = f.validate(prefix+name, v, ds)
		}
	}
	return cty.ObjectVal(out)
}

func (f field) validate(path string, v cty.Value, ds *diagnostics) cty.Value {
	if f.readOnly {
		ds.fail("TFCK-V003", path, "Computed provider attribute cannot be configured.")
	}
	if f.deprecated {
		*ds = append(*ds, Diagnostic{Code: "TFCK-V004", Severity: "warning", Attribute: path, Message: "Deprecated provider attribute."})
	}
	if v.Type().IsPrimitiveType() {
		v, _ = v.Unmark()
	} else {
		v, _ = v.UnmarkDeep()
	}
	return f.coerce(path, v, ds)
}

func (f field) empty() cty.Value {
	if f.isBlock {
		switch f.mode {
		case "list":
			return cty.ListValEmpty(f.nested.ty)
		case "map":
			return cty.MapValEmpty(f.nested.ty)
		case "set":
			return cty.SetValEmpty(f.nested.ty)
		case "group":
			// An absent group has a structural default. Its child arguments
			// become mandatory only if the group itself was supplied.
			attrs := make(map[string]cty.Value, len(f.nested.fields))
			for name, child := range f.nested.fields {
				attrs[name] = child.empty()
			}
			return cty.ObjectVal(attrs)
		}
	}
	return cty.NullVal(f.ty)
}

func (f field) coerce(path string, v cty.Value, ds *diagnostics) cty.Value {
	if f.nested != nil {
		if !v.IsKnown() {
			if v.Type().IsPrimitiveType() {
				return mismatch(path, f.ty, ds)
			}
			if f.min > 0 || f.max > 0 {
				ds.deferCheck(path)
			}
			return cty.UnknownVal(f.ty)
		}
		if !v.CanIterateElements() {
			return mismatch(path, f.ty, ds)
		}
		// Repeated block declarations arrive as tuples, including singletons.
		one := f.mode == "single" || f.mode == "group"
		mapping := v.Type().IsObjectType() || v.Type().IsMapType()
		if one && mapping {
			return f.nested.normalize(path+".", v.AsValueMap(), ds, true)
		}
		if (f.mode == "map") != mapping {
			return mismatch(path, f.ty, ds)
		}
		var list []cty.Value
		keyed := map[string]cty.Value{}
		for it := v.ElementIterator(); it.Next(); {
			k, x := it.Element()
			var y cty.Value
			switch {
			case !x.IsKnown() && !x.Type().IsPrimitiveType():
				y = cty.UnknownVal(f.nested.ty)
			case !x.IsNull() && (x.Type().IsObjectType() || x.Type().IsMapType()):
				y = f.nested.normalize(path+".", x.AsValueMap(), ds, true)
			default:
				return mismatch(path, f.ty, ds)
			}
			if mapping {
				keyed[k.AsString()] = y
			} else {
				list = append(list, y)
			}
		}
		if one {
			if len(list) == 1 {
				return list[0]
			}
			if len(list) > 1 || f.min > 0 || f.required {
				ds.fail("TFCK-V005", path, "Incorrect number of provider blocks.")
			}
			return f.empty()
		}
		if mapping {
			v = cty.ObjectVal(keyed)
		} else {
			v = cty.TupleVal(list)
		}
	}
	result, err := convert.Convert(v, f.ty)
	if err != nil {
		return mismatch(path, f.ty, ds)
	}
	if f.min > 0 || f.max > 0 {
		if !result.Length().IsKnown() {
			ds.deferCheck(path)
		} else if count := uint64(result.LengthInt()); count < f.min || (f.max != 0 && count > f.max) {
			ds.fail("TFCK-V005", path, "Incorrect number of provider blocks.")
		}
	}
	return result
}

func mismatch(path string, ty cty.Type, ds *diagnostics) cty.Value {
	ds.fail("TFCK-V006", path, "Value cannot be converted to the provider's declared type.")
	return cty.UnknownVal(ty)
}
