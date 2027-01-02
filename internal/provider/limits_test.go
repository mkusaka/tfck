package provider

import (
	"math"
	"slices"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/zclconf/go-cty/cty"
)

func TestLimitsOfElements(t *testing.T) {
	compiled := mustCompile(t, &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"kinds": {AttributeType: cty.Set(cty.String), Optional: true}}})
	key := ResourceKey("registry.terraform.io/hashicorp/x", "x_rule")
	r := &Registry{types: map[string]*block{key: compiled}}
	r.WithSource(SourceFacts{Types: map[string]source.Facts{key: {Limits: map[string][]source.Limit{"kinds": {{Kind: "enum", Values: []string{"A", "B"}, Each: true}}}}}})
	text := cty.StringVal
	for _, tc := range []struct {
		value cty.Value
		want  string // The element that is shown.
	}{
		{cty.SetVal([]cty.Value{text("A"), text("B")}), ""},
		{cty.SetVal([]cty.Value{text("A"), text("C")}), `"C"`},
		{cty.TupleVal([]cty.Value{text("A"), text("C")}), `"C"`},
		{cty.TupleVal([]cty.Value{cty.UnknownVal(cty.String), text("C")}), `"C"`},
		{cty.TupleVal([]cty.Value{cty.UnknownVal(cty.String), text("A")}), ""},
		{cty.SetValEmpty(cty.String), ""},
		{cty.NullVal(cty.Set(cty.String)), ""},
		{cty.UnknownVal(cty.Set(cty.String)), ""},
	} {
		ds := r.Validate(t.Context(), key, map[string]cty.Value{"kinds": tc.value})
		if tc.want == "" && len(ds) != 0 || tc.want != "" && (len(ds) != 1 || ds[0].Code != "TFCK-V007" || ds[0].Actual != tc.want) {
			t.Errorf("%#v: %+v", tc.value, ds)
		}
	}
}

func TestGroupsWithBlocks(t *testing.T) {
	inner := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.String, Optional: true}}}
	compiled := mustCompile(t, &tfjson.SchemaBlock{
		Attributes:   map[string]*tfjson.SchemaAttribute{"ids": {AttributeType: cty.List(cty.String), Optional: true}},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"mapping": {NestingMode: tfjson.SchemaNestingModeList, Block: inner}},
	})
	key := ResourceKey("registry.terraform.io/hashicorp/x", "x_balancer")
	r := &Registry{types: map[string]*block{key: compiled}}
	r.WithSource(SourceFacts{Types: map[string]source.Facts{key: {Limits: map[string][]source.Limit{"ids": {{Kind: "exactly_one_of", Fields: []string{"mapping"}}}}}}})
	ids := map[string]cty.Value{"ids": cty.ListVal([]cty.Value{cty.StringVal("a")})}
	item := BlockInstance{Value: cty.ObjectVal(map[string]cty.Value{"name": cty.StringVal("a")})}
	sample := item
	sample.Sample = true
	for _, tc := range []struct {
		name  string
		attrs map[string]cty.Value
		group BlockGroup
		fails bool
	}{
		{"neither", nil, BlockGroup{}, true},
		{"argument", ids, BlockGroup{}, false},
		{"block", nil, BlockGroup{Instances: []BlockInstance{item}}, false},
		{"both", ids, BlockGroup{Instances: []BlockInstance{item}}, true},
		{"perhaps a block", nil, BlockGroup{Instances: []BlockInstance{sample}, UnknownCount: true}, false},
		{"argument and perhaps a block", ids, BlockGroup{Instances: []BlockInstance{sample}, UnknownCount: true}, false},
		{"argument and some blocks", ids, BlockGroup{Instances: []BlockInstance{sample}, UnknownCount: true, AdditionalMin: 1}, true},
	} {
		failed := slices.ContainsFunc(r.ValidateBlocks(t.Context(), key, tc.attrs, NestedBlocks{"mapping": tc.group}), func(d Diagnostic) bool { return d.Code == "TFCK-V007" && d.Severity == "error" })
		if failed != tc.fails {
			t.Errorf("%s: failed %v, want %v", tc.name, failed, tc.fails)
		}
	}
}

func TestNestedGroupsFromSource(t *testing.T) {
	inner := &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"a": {AttributeType: cty.String, Optional: true, Sensitive: true},
			"b": {AttributeType: cty.String, Optional: true},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"part": {NestingMode: "list", Block: &tfjson.SchemaBlock{}}},
	}
	outer := &tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{"rule": {NestingMode: "list", Block: inner}}}
	compiled := mustCompile(t, &tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{"outer": {NestingMode: "list", Block: outer}}})
	text := cty.StringVal("private")
	item := func(a, b cty.Value, src int) BlockInstance {
		return BlockInstance{Value: cty.ObjectVal(map[string]cty.Value{"a": a, "b": b}), Source: src}
	}
	null := cty.NullVal(cty.String)
	both, one, none := item(text, text, 3), item(null, text, 4), item(null, null, 5)
	unknown := item(cty.UnknownVal(cty.String).RefineNotNull(), text, 6)
	sample := both
	sample.Sample = true
	part := item(text, null, 7)
	part.Children = NestedBlocks{"part": {Instances: []BlockInstance{{Value: cty.EmptyObjectVal}}}}
	maybePart := part
	maybePart.Children = NestedBlocks{"part": {UnknownCount: true}}
	key := ResourceKey("registry.terraform.io/hashicorp/x", "x_disk")
	for _, tc := range []struct {
		name, kind, peer string
		items            []BlockInstance
		object           bool
		want             int // Source of the failing instance, or zero.
	}{
		{"absent", "exactly_one_of", "b", nil, false, 0},
		{"both", "exactly_one_of", "b", []BlockInstance{both}, false, 3},
		{"one", "exactly_one_of", "b", []BlockInstance{one}, false, 0},
		{"none", "exactly_one_of", "b", []BlockInstance{none}, false, 5},
		{"two instances, one wrong", "exactly_one_of", "b", []BlockInstance{one, both}, false, 3},
		{"unknown member", "exactly_one_of", "b", []BlockInstance{unknown}, false, 0},
		{"dynamic sample", "exactly_one_of", "b", []BlockInstance{sample}, false, 0},
		{"dynamic sample and real", "exactly_one_of", "b", []BlockInstance{sample, none}, false, 5},
		{"no member for at least one", "at_least_one_of", "b", []BlockInstance{none}, false, 5},
		{"null does not conflict", "conflicts_with", "b", []BlockInstance{one}, false, 0},
		{"missing required peer", "required_with", "b", []BlockInstance{one}, false, 4},
		{"null trigger does not require", "required_with", "b", []BlockInstance{none}, false, 0},
		{"real child block", "conflicts_with", "part", []BlockInstance{part}, false, 7},
		{"uncertain child block", "conflicts_with", "part", []BlockInstance{maybePart}, false, 0},
		{"object alone counts as one", "exactly_one_of", "b", []BlockInstance{none}, true, 0},
		{"object and a child", "exactly_one_of", "b", []BlockInstance{one}, true, 4},
		{"object requires a child", "required_with", "b", []BlockInstance{none}, true, 5},
		{"object conflicts with a child", "conflicts_with", "b", []BlockInstance{one}, true, 4},
		{"object satisfies at least one", "at_least_one_of", "b", []BlockInstance{none}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "outer.rule"
			if !tc.object {
				path += ".a"
			}
			r := &Registry{types: map[string]*block{key: compiled}}
			r.WithSource(SourceFacts{Types: map[string]source.Facts{key: {Limits: map[string][]source.Limit{
				path: {{Kind: tc.kind, Fields: []string{tc.peer}, Object: tc.object}},
			}}}})
			group := BlockGroup{Instances: tc.items, UnknownCount: slices.ContainsFunc(tc.items, func(i BlockInstance) bool { return i.Sample })}
			outer := BlockInstance{Value: cty.ObjectVal(map[string]cty.Value{"rule": cty.DynamicVal}), Children: NestedBlocks{"rule": group}, Source: 2}
			ds := r.ValidateBlocks(t.Context(), key, map[string]cty.Value{"outer": cty.DynamicVal}, NestedBlocks{"outer": {Instances: []BlockInstance{outer}}})
			if tc.want == 0 {
				if len(ds) != 0 {
					t.Fatalf("unexpected diagnostics: %+v", ds)
				}
			} else if len(ds) != 1 || ds[0].Code != "TFCK-V007" || ds[0].Severity != "error" || ds[0].Attribute != path || ds[0].Source != tc.want || ds[0].Possible || ds[0].Actual != "" ||
				ds[0].Message != "Provider argument combination violates "+tc.kind+" ("+path+")." {
				t.Fatalf("got %+v, want %s error at %s from source %d", ds, tc.kind, path, tc.want)
			}
		})
	}
}

func TestGroupsInNestedAttributeValues(t *testing.T) {
	compiled := mustCompile(t, &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"rule": {Optional: true, AttributeNestedType: &tfjson.SchemaNestedAttributeType{
			NestingMode: "list", Attributes: map[string]*tfjson.SchemaAttribute{"a": {AttributeType: cty.String, Optional: true}},
		}},
	}})
	key := ResourceKey("registry.terraform.io/hashicorp/x", "x_disk")
	r := &Registry{types: map[string]*block{key: compiled}}
	r.WithSource(SourceFacts{Types: map[string]source.Facts{key: {Limits: map[string][]source.Limit{
		"rule": {{Kind: "conflicts_with", Fields: []string{"a"}, Object: true}},
	}}}})
	for _, tc := range []struct {
		name  string
		value cty.Value
		fails bool
	}{
		{"absent", cty.NullVal(compiled.fields["rule"].ty), false},
		{"empty object", cty.TupleVal([]cty.Value{cty.EmptyObjectVal}), false},
		{"configured child", cty.TupleVal([]cty.Value{cty.ObjectVal(map[string]cty.Value{"a": cty.StringVal("x")})}), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := r.Validate(t.Context(), key, map[string]cty.Value{"rule": tc.value})
			if tc.fails && (len(ds) != 1 || ds[0].Code != "TFCK-V007" || ds[0].Attribute != "rule") || !tc.fails && len(ds) != 0 {
				t.Fatalf("got %+v, want object group error: %t", ds, tc.fails)
			}
		})
	}
}

func TestBlockCountsFromSource(t *testing.T) {
	inner := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"name": {AttributeType: cty.String, Optional: true}}}
	nested := func(blocks map[string]*tfjson.SchemaBlockType) *tfjson.SchemaBlock {
		return &tfjson.SchemaBlock{Attributes: inner.Attributes, NestedBlocks: blocks}
	}
	compiled, err := compile(nested(map[string]*tfjson.SchemaBlockType{
		"rule":  {NestingMode: tfjson.SchemaNestingModeList, Block: nested(map[string]*tfjson.SchemaBlockType{"part": {NestingMode: tfjson.SchemaNestingModeList, Block: inner}})},
		"entry": {NestingMode: tfjson.SchemaNestingModeList, Block: inner},
	}))
	if err != nil {
		t.Fatal(err)
	}
	key := ResourceKey("registry.terraform.io/hashicorp/x", "x_disk")
	r := &Registry{types: map[string]*block{key: compiled}}
	one := []source.Limit{{Kind: "block_count", Min: 1, Max: 1}}
	r.WithSource(SourceFacts{Types: map[string]source.Facts{key: {Limits: map[string][]source.Limit{
		"rule": one, "rule.part": one, "name": one,
		"entry": {{Kind: "block_count", Min: 2, Max: 4, Optional: true}},
	}}}})
	b := r.schema(key)
	rule := b.fields["rule"]
	if rule.min != 1 || rule.max != 1 || !slices.Contains(b.required, "rule") || rule.nested.fields["part"].min != 1 || !slices.Contains(rule.nested.required, "part") {
		t.Errorf("rule: %d to %d, required %v, inside %v", rule.min, rule.max, b.required, rule.nested.required)
	}
	if slices.Contains(b.required, "name") || len(b.fields["name"].limits) != 0 || compiled.fields["rule"].max != 0 || len(compiled.required) != 0 {
		t.Error("the count applies to an attribute or changes the shared schema")
	}
	value := cty.ObjectVal(map[string]cty.Value{"name": cty.StringVal("test")})
	ruleValue := cty.ObjectVal(map[string]cty.Value{"part": cty.TupleVal([]cty.Value{value})})
	attrs := map[string]cty.Value{"rule": cty.DynamicVal, "entry": cty.DynamicVal}
	blocks := NestedBlocks{"rule": {Instances: []BlockInstance{{Value: ruleValue, Children: NestedBlocks{"part": {Instances: []BlockInstance{{Value: value}}}}}}}}
	tests := []struct {
		name     string
		count    int
		unknown  bool
		more     uint64
		wantFail bool
	}{
		{"omitted", 0, false, 0, false},
		{"below minimum", 1, false, 0, true},
		{"at minimum", 2, false, 0, false},
		{"at maximum", 4, false, 0, false},
		{"above maximum", 5, false, 0, true},
		{"possibly zero", 0, true, 1, false},
		{"possibly enough", 1, true, 1, false},
		{"unbounded", 1, true, 0, false},
	}
	check := func(t *testing.T, d []Diagnostic, fail bool) {
		t.Helper()
		if !fail && len(d) != 0 || fail && (len(d) != 1 || d[0].Code != "TFCK-V005" || d[0].Attribute != "entry" || d[0].Expected != "no blocks or between 2 and 4 blocks") {
			t.Fatalf("got %+v, want count error: %t", d, fail)
		}
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			blocks["entry"] = BlockGroup{Instances: slices.Repeat([]BlockInstance{{Value: value}}, tc.count), UnknownCount: tc.unknown, AdditionalMax: tc.more}
			check(t, r.ValidateBlocks(t.Context(), key, attrs, blocks), tc.wantFail)
		})
	}
	delete(attrs, "entry")
	delete(blocks, "entry")
	check(t, r.ValidateBlocks(t.Context(), key, attrs, blocks), false)
	attrs["rule"] = cty.TupleVal([]cty.Value{ruleValue})
	for _, v := range []cty.Value{cty.EmptyTupleVal, cty.UnknownVal(b.fields["entry"].ty), cty.TupleVal([]cty.Value{value})} {
		attrs["entry"] = v
		check(t, r.Validate(t.Context(), key, attrs), v.IsKnown() && v.LengthInt() == 1)
	}
	// Written in HCL, an argument with the name of a block is an error for any value.
	attrs["rule"] = cty.DynamicVal
	for _, v := range []cty.Value{cty.EmptyTupleVal, cty.DynamicVal, cty.NullVal(cty.String), cty.TupleVal([]cty.Value{value, value})} {
		attrs["entry"] = v
		if d := r.ValidateBlocks(t.Context(), key, attrs, blocks); len(d) != 1 || d[0].Code != "TFCK-V001" || d[0].Attribute != "entry" || d[0].Expected != "entry { ... }" {
			t.Errorf("%#v: %+v", v, d)
		}
	}
}

func TestLimitsFromSource(t *testing.T) {
	names := []string{"size", "kind", "odd", "local", "any", "name", "prefix", "port", "days", "image", "snapshot", "share"}
	limits := map[string][]source.Limit{
		"size":   {{Kind: "enum", Values: []string{"s", "m"}}},
		"kind":   {{Kind: "enum", Values: []string{"A", "B"}, IgnoreCase: true}, {Kind: "required_with", Fields: []string{"days"}}},
		"name":   {{Kind: "length_range", Min: 1, Max: 64}, {Kind: "regex", Pattern: "^a"}},
		"prefix": {{Kind: "conflicts_with", Fields: []string{"name"}}},
		"port":   {{Kind: "integer_range", Min: 1, Max: 65535}},
		"days":   {{Kind: "integer_range", Min: -1, Max: math.MaxInt64}},
		"share":  {{Kind: "number_range", Min: 0, Max: 1}},
		"image":  {{Kind: "exactly_one_of", Fields: []string{"snapshot"}}},
	}
	attrs := map[string]*tfjson.SchemaAttribute{}
	for _, name := range names {
		attrs[name] = &tfjson.SchemaAttribute{AttributeType: cty.String, Optional: true}
	}
	attrs["port"].AttributeType, attrs["days"].AttributeType, attrs["share"].AttributeType = cty.Number, cty.Number, cty.Number
	compiled, err := compile(&tfjson.SchemaBlock{Attributes: attrs})
	if err != nil {
		t.Fatal(err)
	}
	key := ResourceKey("registry.terraform.io/hashicorp/x", "x_disk")
	r := &Registry{types: map[string]*block{key: compiled}}
	r.WithSource(SourceFacts{Types: map[string]source.Facts{key: {Limits: limits}}})
	image := cty.StringVal("i")
	for _, tc := range []struct {
		attrs map[string]cty.Value
		want  string
	}{
		{map[string]cty.Value{"image": image}, ""},
		{map[string]cty.Value{"image": image, "size": cty.StringVal("m"), "kind": cty.StringVal("b"), "name": cty.StringVal("abc"), "port": cty.NumberIntVal(80)}, ""},
		{map[string]cty.Value{"image": image, "size": cty.StringVal("M")}, "size"},
		{map[string]cty.Value{"image": image, "name": cty.StringVal("b")}, "name"},
		{map[string]cty.Value{"image": image, "port": cty.NumberIntVal(0)}, "port"},
		{map[string]cty.Value{"image": image, "share": cty.NumberFloatVal(0.5)}, ""},
		{map[string]cty.Value{"image": image, "share": cty.NumberFloatVal(1.5)}, "share"},
		{map[string]cty.Value{"image": image, "days": cty.NumberIntVal(1)}, "kind"},
		{map[string]cty.Value{"image": image, "size": cty.UnknownVal(cty.String)}, ""},
		{map[string]cty.Value{"image": cty.UnknownVal(cty.String)}, ""},
		{map[string]cty.Value{"image": image, "snapshot": image}, "exactly"},
		{map[string]cty.Value{}, "exactly"},
		{map[string]cty.Value{"image": image, "name": cty.StringVal("a"), "prefix": cty.StringVal("a")}, "conflicts"},
	} {
		ds := r.Validate(t.Context(), key, tc.attrs)
		if tc.want == "" && len(ds) != 0 || tc.want != "" && (len(ds) != 1 || ds[0].Code != "TFCK-V007" || !strings.Contains(ds[0].Attribute+" "+ds[0].Message, tc.want)) {
			t.Errorf("%v: %+v", tc.attrs, ds)
		}
	}
}
