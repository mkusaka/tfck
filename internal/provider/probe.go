package provider

import (
	"context"
	"maps"
	"slices"

	"github.com/zclconf/go-cty/cty"
)

func (r *Registry) HasRPC(resource string) bool {
	b := r.schema(resource)
	return b != nil && b.rpc != nil
}

// Probe reports a new RPC error on exactly attribute, keeping the baseline's
// nested blocks unchanged. Details follow the same redaction as baseline RPC.
func (r *Registry) Probe(ctx context.Context, resource, attribute string, attrs map[string]cty.Value, blocks NestedBlocks, baseline []Diagnostic, witness cty.Value) (Details, bool) {
	b := r.schema(resource)
	if ctx.Err() != nil || b == nil || b.rpc == nil || witness == cty.NilVal || witness.IsMarked() || !witness.IsKnown() || witness.IsNull() {
		return Details{}, false
	}
	f, ok := b.fields[attribute]
	v := attrs[attribute]
	if !ok || f.sensitive || v == cty.NilVal || v.IsKnown() || v.ContainsMarked() {
		return Details{}, false
	}
	rejected := func(d Diagnostic) bool {
		return d.Severity == "error" && !d.Possible && d.topLevel && d.Attribute == attribute
	}
	incomplete := func(d Diagnostic) bool { return d.Code == "TFCK-V009" }
	var baselineRejected, baselineIncomplete bool
	for _, d := range baseline {
		baselineRejected = rejected(d)
		// Schema errors prevent baseline RPC dispatch. Catalog failures do not.
		baselineIncomplete = incomplete(d) || d.Severity == "error" && d.Code != "TFCK-V010" && d.Code != "TFCK-V007"
		if baselineRejected || baselineIncomplete {
			break
		}
	}
	var ds diagnostics
	if !baselineRejected && !baselineIncomplete {
		candidate := maps.Clone(attrs)
		candidate[attribute] = witness
		_, name := resourceParts(resource)
		ds = b.validate(ctx, name, candidate, blocks)
	}
	i := slices.IndexFunc(ds, rejected)
	if shouldWarnProbe(baselineRejected, baselineIncomplete, slices.ContainsFunc(ds, incomplete), i >= 0, ctx.Err() != nil) {
		return ds[i].Details, true
	}
	return Details{}, false
}
