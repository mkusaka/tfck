package provider

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/quick"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
)

func example(t testing.TB) *Registry {
	t.Helper()
	r, err := Load("testdata/aws-schema.json", "testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestConstraintBoundaries(t *testing.T) {
	r := example(t)
	for _, n := range []int64{-1, 0, 1, 899, 900, 901} {
		ds := r.Validate(t.Context(), "aws_sqs_queue", map[string]cty.Value{"delay_seconds": cty.NumberIntVal(n)})
		if (len(ds) == 0) != (0 <= n && n <= 900) {
			t.Fatalf("delay %d: %v", n, ds)
		}
	}
	for _, tc := range []struct {
		value cty.Value
		want  string
	}{
		{cty.NumberFloatVal(1.5), "error"},
		{cty.UnknownVal(cty.Number), "deferred"},
		{cty.StringVal("901").Mark("sensitive"), "error"},
	} {
		ds := r.Validate(t.Context(), "aws_sqs_queue", map[string]cty.Value{"delay_seconds": tc.value})
		if len(ds) != 1 || ds[0].Severity != tc.want {
			t.Fatal(ds)
		}
	}
}

func TestConstraintProperty(t *testing.T) {
	if err := quick.Check(func(a, b, n int64) bool {
		return inRange(n, a, b) == !(n < a || n > b)
	}, &quick.Config{MaxCount: 10000}); err != nil {
		t.Fatal(err)
	}
}

func TestCatalog(t *testing.T) {
	r := example(t)
	if !r.Type("aws_sqs_queue").AttributeType("arn").Equals(cty.String) {
		t.Fatal("missing output type")
	}
	ds := r.Validate(t.Context(), "aws_sqs_queue", map[string]cty.Value{
		"name": cty.StringVal("n"), "name_prefix": cty.StringVal("p"), "arn": cty.StringVal("x"), "unknown": cty.True, "tags": cty.StringVal("x"),
	})
	if len(ds) != 4 || ds[0].Code != "TFCK-V003" || ds[1].Code != "TFCK-V007" || ds[2].Code != "TFCK-V006" || ds[3].Code != "TFCK-V001" {
		t.Fatal(ds)
	}
}

func TestNested(t *testing.T) {
	child := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"key": {AttributeType: cty.String, Required: true}, "derived": {AttributeType: cty.Bool, Computed: true}}}
	b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{"rule": {NestingMode: "list", Block: child, MinItems: 1, MaxItems: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	r := Registry{types: map[string]*block{"example": b}}
	good := cty.ObjectVal(map[string]cty.Value{"key": cty.UnknownVal(cty.String)})
	for _, tc := range []struct {
		rule cty.Value
		want string
	}{
		{cty.TupleVal([]cty.Value{good}), ""},
		{cty.TupleVal([]cty.Value{good, good}), "TFCK-V005"},
		{cty.TupleVal([]cty.Value{cty.EmptyObjectVal}), "TFCK-V002"},
		{cty.DynamicVal, "TFCK-V008"},
		{cty.True, "TFCK-V006"},
	} {
		ds := r.Validate(t.Context(), "example", map[string]cty.Value{"rule": tc.rule})
		if tc.want == "" && len(ds) == 0 {
			continue
		}
		if len(ds) != 1 || ds[0].Code != tc.want {
			t.Fatal(ds)
		}
	}
}

func TestPossiblyNullProviderArguments(t *testing.T) {
	child := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"computed": {AttributeType: cty.String, Computed: true},
		"legacy":   {AttributeType: cty.String, Optional: true, Deprecated: true},
		"shape":    {AttributeType: cty.List(cty.String), Optional: true},
	}}
	for _, nested := range []bool{false, true} {
		root := child
		prefix := ""
		if nested {
			root = &tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{"rule": {NestingMode: "single", Block: child}}}
			prefix = "rule."
		}
		b, err := compile(root)
		if err != nil {
			t.Fatal(err)
		}
		reg := &Registry{types: map[string]*block{"example": b}}
		validate := func(value cty.Value, unsupported bool) []Diagnostic {
			shape := value
			if definite, _ := presence(value); !definite { // No string converts to a list, not even null.
				shape = cty.UnknownVal(cty.List(cty.String)).WithSameMarks(value)
			}
			attrs := map[string]cty.Value{"computed": value, "legacy": value, "shape": shape}
			if unsupported {
				attrs["unknown"] = value
			}
			var blocks NestedBlocks
			if nested {
				blocks = NestedBlocks{"rule": {Instances: []BlockInstance{{Value: cty.ObjectVal(attrs)}}}}
				attrs = map[string]cty.Value{"rule": cty.DynamicVal}
			}
			return reg.ValidateBlocks(t.Context(), "example", attrs, blocks)
		}
		for _, v := range []cty.Value{cty.UnknownVal(cty.String), cty.DynamicVal, cty.NullVal(cty.String), cty.UnknownVal(cty.String).Mark("ephemeral")} {
			// Terraform rejects an unknown value of a computed argument, but looks into blocks later.
			readOnly := !nested && !v.IsNull()
			rest := func(ds []Diagnostic) []Diagnostic {
				kept := slices.DeleteFunc(slices.Clone(ds), func(d Diagnostic) bool { return d.Code == "TFCK-V003" && d.Attribute == "computed" })
				if readOnly != (len(kept) < len(ds)) {
					t.Fatal(readOnly, ds)
				}
				return kept
			}
			if ds := rest(validate(v, true)); len(ds) != 1 || ds[0].Code != "TFCK-V001" || !strings.Contains(ds[0].Message, prefix+"unknown") || ds[0].Actual != Display(v) {
				t.Fatal(ds)
			}
			called := false
			b.rpc = func(_ context.Context, _ string, config cty.Value, _ cty.Type, show bool) []Diagnostic {
				called = true
				if nested {
					config = config.GetAttr("rule")
				}
				if !config.GetAttr("shape").Type().Equals(cty.List(cty.String)) || config.ContainsMarked() || show == v.IsMarked() {
					t.Fatal("RPC did not receive a normalized payload with the expected privacy")
				}
				return nil
			}
			if ds := rest(validate(v, false)); len(ds) != 0 || called == readOnly { // A provider is not asked about what has an error already.
				t.Fatal(called, ds)
			}
			b.rpc = nil
		}
		for _, v := range []cty.Value{cty.UnknownVal(cty.String).RefineNotNull(), cty.StringVal("value").Mark("sensitive")} {
			ds := validate(v, false)
			var got []string
			for _, d := range ds {
				got = append(got, d.Code+":"+d.Attribute)
				if !strings.Contains(d.Message, d.Attribute) || d.Actual != "" && (d.Code != "TFCK-V006" || d.Actual != "string" || v.IsMarked()) {
					t.Fatal(d)
				}
			}
			if !slices.Equal(got, []string{"TFCK-V003:" + prefix + "computed", "TFCK-V004:" + prefix + "legacy", "TFCK-V006:" + prefix + "shape"}) {
				t.Fatal(ds)
			}
		}
	}
}

func TestBlockCardinalityDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name         string
		min, max     uint64
		unknownCount bool
		onlySample   bool
		want         string
	}{
		{"minimum met with no maximum", 1, 0, true, false, ""},
		{"both limits met", 1, 1, false, false, ""},
		{"potential excess", 1, 1, true, false, "TFCK-V008"},
		{"minimum not met", 2, 0, false, false, "TFCK-V005"},
		{"no count can meet both limits", 2, 1, true, false, "TFCK-V005"},
		{"no count can meet both limits without static blocks", 2, 1, true, true, "TFCK-V005"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
				"rule": {NestingMode: "list", Block: &tfjson.SchemaBlock{}, MinItems: tc.min, MaxItems: tc.max},
			}})
			if err != nil {
				t.Fatal(err)
			}
			group := BlockGroup{UnknownCount: tc.unknownCount}
			if !tc.onlySample {
				group.Instances = []BlockInstance{{Value: cty.EmptyObjectVal}}
			}
			if tc.unknownCount {
				group.Instances = append(group.Instances, BlockInstance{Value: cty.EmptyObjectVal, Sample: true})
			}
			var ds diagnostics
			b.normalizeBlocks("", map[string]cty.Value{"rule": cty.DynamicVal}, NestedBlocks{"rule": group}, &ds, false, nil)
			if tc.want == "" && len(ds) == 0 {
				return
			}
			if len(ds) != 1 || ds[0].Code != tc.want || ds[0].Possible {
				t.Fatalf("got %v; want %q", ds, tc.want)
			}
		})
	}
}

func TestCatalogParsing(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fixture.json")
	for _, tc := range []struct {
		rule  string
		valid bool
	}{
		{`{"kind":"regex","pattern":"^ok$"}`, true},
		{`{"kind":"enum","values":["ok"]}`, true},
		{`{"kind":"regex","pattern":"("}`, false},
		{`{"kind":"enum","typo":[]}`, false},
		{`{"kind":"exactly_one_of","fields":["key"]}`, false},
	} {
		if os.WriteFile(file, []byte(`{"version":1,"resources":{"example":{"key":[`+tc.rule+`]}}}`), 0600) != nil {
			t.Fatal("write fixture")
		}
		r, err := Load("", file)
		if (err == nil) != tc.valid {
			t.Fatal(tc.rule)
		}
		if tc.valid {
			ds := r.Validate(t.Context(), "example", map[string]cty.Value{"key": cty.StringVal("bad")})
			if len(ds) != 1 || ds[0].Code != "TFCK-V007" {
				t.Fatal(ds)
			}
		}
	}
}

func FuzzConstraint(f *testing.F) {
	r := example(f)
	f.Add("901")
	f.Add("1.1")
	f.Add("abc")
	f.Add("between 1 and 2.")
	f.Add(`Possible values: ["A", "B"]`)
	fuzzSchemaCache := seedSchemaCacheFuzz(f)
	f.Fuzz(func(t *testing.T, s string) {
		checkDocumentedText(t, s)
		fuzzSchemaCache(s)
		ds := r.Validate(t.Context(), "aws_sqs_queue", map[string]cty.Value{"delay_seconds": cty.StringVal(s)})
		if len(ds) > 1 {
			t.Fatal("duplicate diagnostics")
		}
	})
}

func BenchmarkValidate(b *testing.B) {
	r := example(b)
	attrs := map[string]cty.Value{"delay_seconds": cty.NumberIntVal(5), "name": cty.StringVal("queue")}
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if ds := r.Validate(ctx, "aws_sqs_queue", attrs); len(ds) != 0 {
			b.Fatal(ds)
		}
	}
}

func TestUnknownCombination(t *testing.T) {
	for _, tc := range []struct {
		kind string
		a, b cty.Value
		want string
	}{
		{"conflicts_with", cty.True, cty.DynamicVal, "deferred"},
		{"conflicts_with", cty.NilVal, cty.DynamicVal, ""},
		{"required_with", cty.NilVal, cty.True, "error"},
		{"exactly_one_of", cty.DynamicVal, cty.NilVal, "deferred"},
		{"exactly_one_of", cty.True, cty.True, "error"},
		{"exactly_one_of", cty.UnknownVal(cty.Bool).RefineNotNull(), cty.NilVal, ""},
		{"at_least_one_of", cty.True, cty.DynamicVal, ""},
		{"at_least_one_of", cty.NilVal, cty.NullVal(cty.String), "error"},
	} {
		var ds diagnostics
		c := Constraint{Kind: tc.kind, Fields: []string{"b"}}
		c.check("a", map[string]cty.Value{"a": tc.a, "b": tc.b}, &ds)
		if len(ds) == 0 && tc.want == "" {
			continue
		}
		if len(ds) != 1 || ds[0].Severity != tc.want {
			t.Fatalf("%s: %v", tc.kind, ds)
		}
	}
}

func TestWireShape(t *testing.T) {
	child := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"key": {AttributeType: cty.String, Required: true}, "computed": {AttributeType: cty.Bool, Computed: true}}}
	b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{
		"list":   {NestingMode: "list", Block: child},
		"single": {NestingMode: "single", Block: child},
		"map":    {NestingMode: "map", Block: child},
		"set":    {NestingMode: "set", Block: child},
	}})
	if err != nil {
		t.Fatal(err)
	}
	item := cty.ObjectVal(map[string]cty.Value{"key": cty.StringVal("example")})
	instances := cty.TupleVal([]cty.Value{item})
	var ds diagnostics
	out := b.normalize("", map[string]cty.Value{"single": instances, "map": cty.ObjectVal(map[string]cty.Value{"x": item}), "set": instances}, &ds, true)
	if len(ds) != 0 || !out.Type().Equals(b.ty) || !out.GetAttr("single").GetAttr("computed").IsNull() || out.GetAttr("list").LengthInt() != 0 {
		t.Fatal("invalid provider configuration shape")
	}
}

func TestGroupDefault(t *testing.T) {
	child := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"key": {AttributeType: cty.String, Required: true}}}
	b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{"group": {NestingMode: "group", Block: child}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, attrs := range []map[string]cty.Value{nil, {"group": cty.EmptyTupleVal}, {"group": cty.NullVal(cty.DynamicPseudoType)}} {
		var ds diagnostics
		got := b.normalize("", attrs, &ds, true)
		if len(ds) != 0 || got.GetAttr("group").IsNull() || !got.GetAttr("group").GetAttr("key").IsNull() {
			t.Fatal("group fallback must be a structural default")
		}
	}
	for _, materialize := range []bool{false, true} {
		var nullable diagnostics
		b.normalize("", map[string]cty.Value{"group": cty.DynamicVal}, &nullable, materialize)
		if len(nullable) != 0 {
			t.Fatal("possibly null group must stay silent", nullable)
		}
		for _, x := range []cty.Value{cty.EmptyObjectVal, cty.UnknownVal(cty.String).RefineNotNull(), cty.TupleVal([]cty.Value{cty.UnknownVal(cty.Bool)})} {
			var ds diagnostics
			b.normalize("", map[string]cty.Value{"group": x}, &ds, materialize)
			if len(ds) != 1 || ds[0].Severity != "error" {
				t.Fatal("invalid supplied group escaped validation")
			}
		}
	}
}
