package provider

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

func TestEphemeralNestedPaths(t *testing.T) {
	leaf := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"secret": {WriteOnly: true, AttributeType: cty.Object(map[string]cty.Type{"content": cty.String})},
		"plain":  {Optional: true, AttributeType: cty.String},
	}}
	b, err := compile(&tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"value": {Optional: true, AttributeNestedType: &tfjson.SchemaNestedAttributeType{NestingMode: "list", Attributes: leaf.Attributes}},
			"plain": {Optional: true, AttributeType: cty.String},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"outer": {NestingMode: "list", Block: &tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{"inner": {NestingMode: "list", Block: leaf}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &Registry{types: map[string]*block{"example_item": b}}
	secret := cty.StringVal("hidden").Mark("ephemeral")
	plain := cty.StringVal("shown")
	obj := func(val cty.Value) cty.Value {
		return cty.ObjectVal(map[string]cty.Value{"plain": val, "secret": cty.ObjectVal(map[string]cty.Value{"content": secret})})
	}
	collection := func(v cty.Value) cty.Value { return cty.ListVal([]cty.Value{v}) }
	for _, tc := range []struct {
		name  string
		value cty.Value
		want  string
	}{
		{"inside write-only object", collection(obj(plain)), ""},
		{"write-only object with independent possible sensitivity", marks.Maybe(collection(obj(plain)), "sensitive"), ""},
		{"another child forbidden", collection(obj(secret)), "error"},
		{"outer mark forbidden", collection(obj(plain)).Mark("ephemeral"), "error"},
		{"possible leaf", collection(cty.ObjectVal(map[string]cty.Value{"plain": marks.Maybe(plain, "ephemeral")})), "deferred"},
		{"symbolic element", marks.WithElement(cty.UnknownVal(b.fields["value"].ty), obj(plain)), "deferred"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := r.EphemeralDiagnostics("example_item", map[string]cty.Value{"value": tc.value, "unsupported": secret, "plain": cty.NilVal}, nil)
			if tc.want == "" && len(ds) != 0 || tc.want != "" && (len(ds) != 1 || ds[0].Severity != tc.want || ds[0].Attribute != "value") {
				t.Fatalf("got %+v; want %q", ds, tc.want)
			}
		})
	}
	blocks := NestedBlocks{"outer": {Instances: []BlockInstance{{Value: cty.ObjectVal(map[string]cty.Value{"inner": cty.DynamicVal.Mark("ephemeral")}), Source: 3, Children: NestedBlocks{
		"inner": {Instances: []BlockInstance{{Value: obj(secret), Sample: true, Source: 7}}},
	}}}}, "plain": {Instances: []BlockInstance{{Value: obj(secret)}}}}
	if ds := r.EphemeralDiagnostics("example_item", map[string]cty.Value{"outer": cty.DynamicVal.Mark("ephemeral")}, blocks); len(ds) != 1 || ds[0].Attribute != "outer.inner.plain" || !ds[0].Possible || ds[0].Source != 7 || ds[0].Severity != "error" {
		t.Fatalf("nested ephemeral finding: %+v", ds)
	}
}

func TestSensitiveNestedValuesAndRPC(t *testing.T) {
	leaf := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"token": {AttributeType: cty.String, Sensitive: true},
		"plain": {AttributeType: cty.String},
	}}
	b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"group": {NestingMode: "group", Block: leaf},
		"entry": {NestingMode: "list", Block: leaf},
		"clean": {NestingMode: "list", Block: &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"value": {AttributeType: cty.String}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := &Registry{types: map[string]*block{"example_item": b}}
	v := cty.MapVal(map[string]cty.Value{"token": cty.StringVal("hidden"), "plain": cty.StringVal("shown")})
	got := r.MarkSensitive("example_item", "group", v)
	if !got.Index(cty.StringVal("token")).HasMark("sensitive") || got.Index(cty.StringVal("plain")).IsMarked() || got.IsMarked() {
		t.Fatalf("group mark at the wrong location: %#v", got)
	}
	unmarked := cty.UnknownVal(b.fields["clean"].ty)
	if got := r.MarkSensitive("example_item", "clean", unmarked); !got.RawEquals(unmarked) {
		t.Fatalf("public block was marked: %#v", got)
	}
	for _, marked := range []bool{false, true} {
		attrs := map[string]cty.Value{"clean": cty.DynamicVal}
		child := cty.ObjectVal(map[string]cty.Value{"value": cty.StringVal("normal")})
		item := BlockInstance{Value: child}
		if marked {
			item.Children = NestedBlocks{"unsupported": {Instances: []BlockInstance{{Value: child.Mark("sensitive")}}}}
		}
		b.rpc = func(_ context.Context, _ string, _ cty.Value, _ cty.Type, show bool) []Diagnostic {
			if show == marked {
				t.Errorf("nested supplied marks not reflected in RPC policy: %t", show)
			}
			return nil
		}
		if ds := r.ValidateBlocks(t.Context(), "example_item", attrs, NestedBlocks{"clean": {Instances: []BlockInstance{item}}}); len(ds) != 0 {
			t.Fatalf("valid clean block: %+v", ds)
		}
	}
	f := b.fields["entry"]
	var ds diagnostics
	got = f.coerce("entry", cty.TupleVal([]cty.Value{cty.UnknownVal(f.nested.ty)}), &ds)
	if !got.ContainsMarked() || len(ds) != 0 {
		t.Fatalf("unknown sensitive element was not redacted: %#v %+v", got, ds)
	}
}

func TestLimitsAndBlockedCatalogFindings(t *testing.T) {
	limit := Constraint{Kind: "regex", Pattern: "^ok$", pattern: regexp.MustCompile("^ok$")}
	doc := Constraint{Kind: "enum", Values: []string{"ok", "good"}}
	b := &block{fields: map[string]field{
		"public": {ty: cty.String, documented: &doc, limits: []Constraint{limit}},
		"secret": {ty: cty.String, documented: &doc, sensitive: true},
		"plain":  {ty: cty.String, documented: &doc},
	}}
	key := ResourceKey(schema2Address, "sample_item")
	r := &Registry{types: map[string]*block{key: b}, rules: resources{key: {"bad.argument": {{Kind: "enum", Values: []string{"ok"}}}}}, provenance: map[string]origin{key: {Provider: schema2Address, Version: "1.2.3"}}, clients: []*connection{nil}}
	if got := r.Limits(key, "public"); len(got) != 1 || got[0].Kind != "regex" {
		t.Fatalf("source limits were ignored: %+v", got)
	}
	if got := r.Limits(key, "plain"); len(got) != 1 || got[0].Kind != "enum" || len(r.Limits(key, "secret")) != 0 || len(r.Limits(key, "missing")) != 0 {
		t.Fatalf("documented limits did not respect field visibility: %+v", got)
	}
	if ds := r.Validate(t.Context(), key, map[string]cty.Value{"bad.argument": cty.StringVal("bad")}); !slices.ContainsFunc(ds, func(d Diagnostic) bool { return d.Code == "TFCK-V007" && d.Attribute == "" }) {
		t.Fatalf("invalid argument name should not be emitted: %+v", ds)
	}
	view := r.WithProviderPins(nil)
	if view == r || len(view.clients) != 0 || !r.CatalogAvailable(key) || view.CatalogAvailable(key) {
		t.Fatal("an unreadable lockfile did not isolate catalog checks on the view")
	}
	if ds := view.Validate(t.Context(), key, nil); len(ds) != 1 || ds[0].Code != "TFCK-V011" || !strings.Contains(ds[0].Message, "verify the provider lockfile") {
		t.Fatalf("unreadable lockfile finding: %+v", ds)
	}
	if _, _, ok := view.DiagnosticProvenance(key, "TFCK-V007"); ok {
		t.Fatal("blocked constraints must not get provenance")
	}
	if address, version, ok := view.DiagnosticProvenance(key, "TFCK-V011"); !ok || address != schema2Address || version != "1.2.3" {
		t.Fatalf("drift diagnostic lost provenance: %q %q %t", address, version, ok)
	}
}

func TestProbeRequiresUsableBaseline(t *testing.T) {
	const resource = "example_item"
	f := field{ty: cty.String}
	b := &block{ty: cty.Object(map[string]cty.Type{"name": cty.String}), fields: map[string]field{"name": f}}
	r := &Registry{types: map[string]*block{resource: b}}
	witness := cty.StringVal("test")
	attrs := map[string]cty.Value{"name": cty.UnknownVal(cty.String)}
	if r.HasRPC(resource) {
		t.Fatal("offline schema has no RPC")
	}
	if _, ok := r.Probe(t.Context(), resource, "name", attrs, nil, nil, witness); ok {
		t.Fatal("offline schema accepted a probe")
	}
	for _, tc := range []struct {
		name      string
		attribute string
		attrs     map[string]cty.Value
		witness   cty.Value
		baseline  []Diagnostic
		want      bool
	}{
		{"nil witness", "name", attrs, cty.NilVal, nil, false},
		{"missing value", "name", nil, witness, nil, false},
		{"undefined field", "unknown", map[string]cty.Value{"unknown": cty.UnknownVal(cty.String)}, witness, nil, false},
		{"baseline RPC rejected", "name", attrs, witness, []Diagnostic{{Severity: "error", Code: "TFCK-V010", Attribute: "name", topLevel: true}, {Severity: "warning"}}, false},
		{"baseline schema rejected", "name", attrs, witness, []Diagnostic{{Severity: "error", Code: "TFCK-V006"}, {Severity: "warning"}}, false},
		{"baseline deferred", "name", attrs, witness, rpcFailure(), false},
		{"baseline warning", "name", attrs, witness, []Diagnostic{{Severity: "warning", Code: "TFCK-V004"}}, true},
		{"catalog does not block RPC", "name", attrs, witness, []Diagnostic{{Severity: "error", Code: "TFCK-V007"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			b.rpc = func(_ context.Context, _ string, _ cty.Value, _ cty.Type, _ bool) []Diagnostic {
				calls++
				return []Diagnostic{rpcDiagnostic(false, tftypes.NewAttributePath().WithAttributeName("name"), "", "", cty.NilVal)}
			}
			if _, got := r.Probe(t.Context(), resource, tc.attribute, tc.attrs, nil, tc.baseline, tc.witness); got != tc.want || (calls == 1) != tc.want {
				t.Fatalf("probe=%t, calls=%d; want probe and dispatch %t", got, calls, tc.want)
			}
		})
	}
}

func TestRPCPathCannotReuseUnresolvedValues(t *testing.T) {
	p := tftypes.NewAttributePath().WithAttributeName("field")
	plain := cty.StringVal("private value")
	known := cty.ObjectVal(map[string]cty.Value{"field": plain})
	unknown := cty.ObjectVal(map[string]cty.Value{"field": cty.UnknownVal(cty.String)})
	for _, tc := range []struct {
		path              *tftypes.AttributePath
		config            cty.Value
		attribute, actual string
		topLevel          bool
	}{
		{p, known, "field", `"private value"`, true},
		{p, cty.NilVal, "field", "", true},
		{p.WithAttributeName("bad.name"), known, "field.\x00", "", false},
		{p.WithAttributeName("not_a_field"), known, "field.not_a_field", "", false},
		{p.WithAttributeName("not_a_field"), unknown, "field.not_a_field", "", false},
		{p.WithElementKeyValue(tftypes.NewValue(tftypes.String, "not-at-this-path")), known, "field", "", false},
	} {
		d := rpcDiagnostic(false, tc.path, "", "", tc.config)
		if d.Attribute != tc.attribute || d.Actual != tc.actual || d.topLevel != tc.topLevel {
			t.Errorf("%v: got %+v, want %q, %q, exact=%t", tc.path, d, tc.attribute, tc.actual, tc.topLevel)
		}
	}
	b := &block{ty: known.Type(), fields: map[string]field{"field": {ty: cty.String, sensitive: true}}}
	b.rpc = func(_ context.Context, _ string, _ cty.Value, _ cty.Type, show bool) []Diagnostic {
		if show {
			t.Error("schema-sensitive input should redact details")
		}
		return []Diagnostic{
			rpcDiagnostic(false, p.WithAttributeName("not_a_field"), "", "", cty.NilVal),
		}
	}
	r := &Registry{types: map[string]*block{"sample_item": b}}
	if ds := r.Validate(t.Context(), "sample_item", map[string]cty.Value{"field": plain}); len(ds) != 1 || ds[0].Attribute != "" || ds[0].Severity != "error" || ds[0].Possible {
		t.Fatalf("unrecognized attribute step: %+v", ds)
	}
}

func TestRPCSourceWithUnusableSelectors(t *testing.T) {
	leaf := &block{ty: cty.EmptyObject}
	b := &block{fields: map[string]field{"entry": {mode: "list", nested: leaf}, "map": {mode: "map", nested: leaf}, "plain": {ty: cty.String}}}
	groups := NestedBlocks{
		"entry": {Instances: []BlockInstance{{Source: 1}, {Source: 2}}},
		"map":   {Instances: []BlockInstance{{Source: 17, Label: cty.StringVal("key"), Sample: true}, {Source: 18, Label: cty.StringVal("other")}, {Source: 19, Label: cty.NullVal(cty.String)}}},
		"plain": {Instances: []BlockInstance{{Source: 23}}},
	}
	for _, p := range []*tftypes.AttributePath{
		nil,
		tftypes.NewAttributePath().WithAttributeName("entry").WithElementKeyInt(-1).WithAttributeName("name"),
		tftypes.NewAttributePath().WithAttributeName("map").WithElementKeyString("key").WithAttributeName("name"),
		tftypes.NewAttributePath().WithAttributeName("map").WithElementKeyString("").WithAttributeName("name"),
		tftypes.NewAttributePath().WithAttributeName("plain").WithAttributeName("name"),
	} {
		if got := b.rpcSource(groups, p); got != 0 {
			t.Errorf("%v: attributed diagnostic to source %d", p, got)
		}
	}
	attr := tftypes.AttributeName("field")
	if got, ok := rpcAttribute(&attr); !ok || got != attr {
		t.Fatalf("attribute pointer not resolved: %q %t", got, ok)
	}
	var absent *tftypes.AttributeName
	if _, ok := rpcAttribute(absent); ok {
		t.Fatal("nil attribute pointer resolved")
	}
}
