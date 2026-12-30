package provider

import (
	"context"
	"maps"
	"slices"

	"github.com/zclconf/go-cty/cty"
)

func (r *Registry) HasRPC(resource string) bool {
	b := r.types[resource]
	return b != nil && b.rpc != nil
}

// Probe reports a new RPC error on exactly attribute, keeping the baseline's
// nested blocks unchanged. Neither provider text nor keys escape.
func (r *Registry) Probe(ctx context.Context, resource, attribute string, attrs map[string]cty.Value, blocks NestedBlocks, baseline []Diagnostic, witness cty.Value) bool {
	if ctx.Err() != nil || !r.HasRPC(resource) || witness == cty.NilVal || witness.IsMarked() || !witness.IsKnown() || witness.IsNull() {
		return false
	}
	b := r.types[resource]
	f, ok := b.fields[attribute]
	v := attrs[attribute]
	if !ok || f.sensitive || v == cty.NilVal || v.IsKnown() || v.ContainsMarked() {
		return false
	}
	rejected := func(d Diagnostic) bool {
		return d.Severity == "error" && !d.Possible && d.topLevel && d.Attribute == attribute
	}
	for _, d := range baseline {
		// Schema errors prevent baseline RPC dispatch. Catalog failures do not.
		if d.Code == "TFCK-V009" || rejected(d) || d.Severity == "error" && d.Code != "TFCK-V010" && d.Code != "TFCK-V007" {
			return false
		}
	}
	candidate := maps.Clone(attrs)
	candidate[attribute] = witness
	ds := b.validate(ctx, resource, candidate, blocks)
	return ctx.Err() == nil && !slices.ContainsFunc(ds, func(d Diagnostic) bool { return d.Code == "TFCK-V009" }) && slices.ContainsFunc(ds, rejected)
}
