package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/zclconf/go-cty/cty"
)

func TestProbeValidation(t *testing.T) {
	path := tftypes.NewAttributePath().WithAttributeName("delay")
	diagnose := func(warn bool, path *tftypes.AttributePath) Diagnostic {
		return rpcDiagnostic(warn, path, "", "", cty.NilVal)
	}
	possible, deferred := diagnose(false, path), diagnose(false, path)
	possible.Possible = true
	deferred.Severity = "deferred"
	for _, tc := range []struct {
		name      string
		baseline  []Diagnostic
		candidate []Diagnostic
		skip      bool
		cancel    bool
		want      bool
	}{
		{name: "new exact error", candidate: []Diagnostic{diagnose(false, path)}, want: true},
		{name: "unrelated baseline error", baseline: []Diagnostic{diagnose(false, tftypes.NewAttributePath().WithAttributeName("other"))}, candidate: []Diagnostic{diagnose(false, path)}, want: true},
		{name: "already rejected", baseline: []Diagnostic{diagnose(false, path)}, candidate: []Diagnostic{diagnose(false, path)}, skip: true},
		{name: "baseline unavailable", baseline: rpcFailure(), skip: true},
		{name: "invalid baseline schema", baseline: []Diagnostic{{Code: "TFCK-V002", Severity: "error"}}, skip: true},
		{name: "candidate unavailable", candidate: append(rpcFailure(), diagnose(false, path))},
		{name: "cancelled during RPC", candidate: []Diagnostic{diagnose(false, path)}, cancel: true},
		{name: "baseline catalog failure", baseline: []Diagnostic{{Code: "TFCK-V007", Severity: "error", Attribute: "delay"}}, candidate: []Diagnostic{diagnose(false, path)}, want: true},
		{name: "warning", candidate: []Diagnostic{diagnose(true, path)}},
		{name: "representative error", candidate: []Diagnostic{possible}},
		{name: "deferred block conflict", candidate: []Diagnostic{deferred}},
		{name: "no path", candidate: []Diagnostic{diagnose(false, nil)}},
		{name: "different path", candidate: []Diagnostic{diagnose(false, tftypes.NewAttributePath().WithAttributeName("other"))}},
		{name: "element path", candidate: []Diagnostic{diagnose(false, path.WithElementKeyInt(0))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attrs := map[string]cty.Value{"delay": cty.UnknownVal(cty.Number), "other": cty.UnknownVal(cty.String), "gate": cty.StringVal("strict")}
			ty := cty.Object(map[string]cty.Type{"delay": cty.Number, "other": cty.String, "gate": cty.String, "omitted": cty.Bool})
			calls := 0
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b := &block{ty: ty, fields: map[string]field{"delay": {ty: cty.Number}, "other": {ty: cty.String}, "gate": {ty: cty.String}, "omitted": {ty: cty.Bool}}}
			b.rpc = func(_ context.Context, name string, got cty.Value, typ cty.Type, showDetails bool) []Diagnostic {
				calls++
				want := cty.ObjectVal(map[string]cty.Value{"delay": cty.NumberIntVal(1200), "other": attrs["other"], "gate": attrs["gate"], "omitted": cty.NullVal(cty.Bool)})
				if name != "queue" || !got.RawEquals(want) || !typ.Equals(ty) || !showDetails {
					t.Fatal("probe changed more than the target attribute")
				}
				if tc.cancel {
					cancel()
				}
				return tc.candidate
			}
			r := &Registry{types: map[string]*block{"queue": b}}
			if _, got := r.Probe(ctx, "queue", "delay", attrs, nil, tc.baseline, cty.NumberIntVal(1200)); got != tc.want || (calls == 0) != tc.skip || attrs["delay"].IsKnown() {
				t.Fatalf("rejected = %v, calls = %d", got, calls)
			}
			cancel()
			before := calls
			if _, rejected := r.Probe(ctx, "queue", "delay", attrs, nil, nil, cty.NumberIntVal(1200)); rejected || calls != before {
				t.Fatal("canceled probe dispatched")
			}
		})
	}
}

func TestProbeFilters(t *testing.T) {
	calls := 0
	b := &block{ty: cty.Object(map[string]cty.Type{"a": cty.Number, "s": cty.Number}), fields: map[string]field{"a": {ty: cty.Number}, "s": {ty: cty.Number, sensitive: true}}}
	b.rpc = func(context.Context, string, cty.Value, cty.Type, bool) []Diagnostic {
		calls++
		return []Diagnostic{rpcDiagnostic(false, tftypes.NewAttributePath().WithAttributeName("a"), "", "", cty.NilVal)}
	}
	r := &Registry{types: map[string]*block{"x": b, "plain": {}}}
	unknown, one := cty.UnknownVal(cty.Number), cty.NumberIntVal(1)
	probe := func(resource, name string, value, witness cty.Value) bool {
		_, ok := r.Probe(t.Context(), resource, name, map[string]cty.Value{name: value}, nil, nil, witness)
		return ok
	}
	if !probe("x", "a", unknown, one) || calls != 1 {
		t.Fatal("expected a probe")
	}
	for i, got := range []bool{
		probe("plain", "a", unknown, one), probe("none", "a", unknown, one),
		probe("x", "nope", unknown, one), probe("x", "s", unknown, one),
		probe("x", "a", one, one), probe("x", "a", cty.NilVal, one), probe("x", "a", unknown.Mark("m"), one),
		probe("x", "a", unknown, cty.NilVal), probe("x", "a", unknown, one.Mark("m")), probe("x", "a", unknown, unknown), probe("x", "a", unknown, cty.NullVal(cty.Number)),
	} {
		if got || calls != 1 {
			t.Fatal("probed", i)
		}
	}
}
