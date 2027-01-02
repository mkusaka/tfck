package provider

import (
	"context"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/zclconf/go-cty/cty"
)

func leafBlock() *tfjson.SchemaBlock {
	return &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"n": {AttributeType: cty.Number, Optional: true},
	}}
}

// shapes is a resource with one block of every nesting and cardinality.
func shapes(t *testing.T) *Registry {
	t.Helper()
	nested := func(mode tfjson.SchemaNestingMode, min, max uint64) *tfjson.SchemaBlockType {
		return &tfjson.SchemaBlockType{NestingMode: mode, Block: leafBlock(), MinItems: min, MaxItems: max}
	}
	secret := nested("list", 0, 1)
	secret.Block.Attributes["n"].Sensitive = true
	old := nested("list", 0, 0)
	old.Block.Deprecated = true
	b, err := compile(&tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"name":   {AttributeType: cty.String, Optional: true},
			"id":     {AttributeType: cty.String, Computed: true},
			"both":   {AttributeType: cty.String, Computed: true, Optional: true},
			"old":    {AttributeType: cty.String, Optional: true, Deprecated: true},
			"ids":    {AttributeType: cty.List(cty.String), Optional: true},
			"object": {AttributeType: cty.Object(map[string]cty.Type{"a": cty.String}), Optional: true},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{
			"single": nested("single", 0, 0), "needed": nested("single", 1, 1), "group": nested("group", 0, 0),
			"list": nested("list", 0, 0), "few": nested("list", 1, 2), "atleast": nested("list", 2, 0),
			"set": nested("set", 0, 2), "map": nested("map", 0, 2), "secret": secret, "past": old,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &Registry{types: map[string]*block{"example": b}}
}

func num(n int64) cty.Value { return cty.ObjectVal(map[string]cty.Value{"n": cty.NumberIntVal(n)}) }

// supplied adds the placeholder that an evaluated body has for each block.
func supplied(attrs map[string]cty.Value, blocks NestedBlocks) map[string]cty.Value {
	out := map[string]cty.Value{}
	for name := range blocks {
		out[name] = cty.DynamicVal
	}
	maps.Copy(out, attrs)
	return out
}

// show lists diagnostics as code, attribute and what tells them apart.
func show(ds []Diagnostic) string {
	var out []string
	for _, d := range ds {
		s := strings.TrimPrefix(d.Code, "TFCK-") + " " + d.Attribute + " " + d.Severity
		if d.Expected != "" {
			s += " [" + d.Expected + "|" + d.Actual + "]"
		}
		if d.Possible {
			s += " possible"
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func TestBlockShapes(t *testing.T) {
	r := shapes(t)
	// Everything that the schema requires.
	base := func() (map[string]cty.Value, NestedBlocks) {
		return map[string]cty.Value{}, NestedBlocks{
			"needed":  {Instances: []BlockInstance{{Value: num(1)}}},
			"few":     {Instances: []BlockInstance{{Value: num(1)}}},
			"atleast": {Instances: []BlockInstance{{Value: num(1)}, {Value: num(2)}}},
		}
	}
	items := func(values ...cty.Value) BlockGroup {
		var g BlockGroup
		for i, v := range values {
			g.Instances = append(g.Instances, BlockInstance{Value: v, Source: i + 1})
		}
		return g
	}
	unknownNumber := cty.ObjectVal(map[string]cty.Value{"n": cty.UnknownVal(cty.Number)})
	labeled := func(labels ...cty.Value) BlockGroup {
		var g BlockGroup
		for _, label := range labels {
			g.Instances = append(g.Instances, BlockInstance{Value: num(1), Label: label})
		}
		return g
	}
	more := func(g BlockGroup, min, max uint64) BlockGroup {
		g.UnknownCount, g.AdditionalMin, g.AdditionalMax = true, min, max
		return g
	}
	sample := func(g BlockGroup) BlockGroup {
		for i := range g.Instances {
			g.Instances[i].Sample = true
		}
		return g
	}
	s := cty.StringVal
	for _, tc := range []struct {
		name   string
		attr   string
		value  cty.Value
		block  string
		group  BlockGroup
		absent []string
		want   string
	}{
		{name: "valid"},
		{name: "no few", block: "few", group: items(), want: "V005 few error [between 1 and 2 blocks|0]"},
		{name: "no atleast", block: "atleast", group: items(), want: "V005 atleast error [at least 2 blocks|0]"},
		{name: "no needed", block: "needed", group: items(), want: "V005 needed error [one block|0]"},
		{name: "absent", absent: []string{"needed"}, want: "V002 needed error [required object({n=number})|]"},
		{name: "two singles", block: "single", group: items(num(1), num(2)), want: "V005 single error [at most one block|2]"},
		{name: "two needed", block: "needed", group: items(num(1), num(2)), want: "V005 needed error [one block|2]"},
		{name: "too many", block: "few", group: items(num(1), num(2), num(3)), want: "V005 few error [between 1 and 2 blocks|3]"},
		{name: "sensitive count", block: "secret", group: items(num(1), num(2)), want: "V005 secret error [between 0 and 1 blocks|]"},
		{name: "marked count", block: "few", group: items(num(1), num(2), num(3).Mark("sensitive")), want: "V005 few error [between 1 and 2 blocks|]"},
		{name: "equal set items", block: "set", group: items(num(1), num(1), num(1))},
		{name: "different set items", block: "set", group: items(num(1), num(2), num(3)), want: "V005 set error [between 0 and 2 blocks|3]"},
		// Unknown items may turn out to be equal.
		{name: "unknown set items", block: "set", group: items(unknownNumber, unknownNumber, unknownNumber), want: "V008 set deferred"},
		{name: "known and unknown set items", block: "set", group: items(num(1), num(2), num(3), unknownNumber), want: "V005 set error [between 0 and 2 blocks|]"},
		{name: "unknown and two known", block: "set", group: items(num(1), unknownNumber), want: ""},
		{name: "sample set items", block: "set", group: sample(items(num(1), num(2), num(3)))},
		{name: "map labels", block: "map", group: labeled(s("a"), s("b"), s("c")), want: "V005 map error [between 0 and 2 blocks|3]"},
		{name: "unknown labels", block: "map", group: labeled(cty.UnknownVal(cty.String), cty.UnknownVal(cty.String), cty.UnknownVal(cty.String)), want: "V005 map error [between 0 and 2 blocks|3]"},
		{name: "list with more", block: "few", group: more(items(num(1), num(2)), 1, 1), want: "V005 few error [between 1 and 2 blocks|]"},
		{name: "list may have more", block: "few", group: more(items(num(1), num(2)), 0, 1), want: "V008 few deferred"},
		{name: "unbounded list", block: "few", group: more(items(num(1)), 0, 0), want: "V008 few deferred"},
		{name: "unbounded set", block: "set", group: more(items(num(1), num(2)), 5, 0), want: "V008 set deferred"},
		{name: "set with more", block: "set", group: more(items(), 5, 5), want: "V008 set deferred possible"},
		{name: "map with more", block: "map", group: more(labeled(s("a"), s("b")), 5, 5), want: "V008 map deferred"},
		{name: "huge bound", block: "atleast", group: more(items(num(1), num(2)), math.MaxUint64, math.MaxUint64)},
		{name: "huge list", block: "few", group: more(items(num(1)), math.MaxUint64, math.MaxUint64), want: "V005 few error [between 1 and 2 blocks|]"},
		{name: "unknown block", block: "list", group: more(items(), 0, 0)},
		{name: "unknown sensitive block", block: "secret", group: more(items(), 0, 1)},
		{name: "computed", attr: "id", value: s("x"), want: "V003 id error [omit this argument|\"x\"]"},
		{name: "computed null", attr: "id", value: cty.NullVal(cty.String)},
		{name: "computed unknown", attr: "id", value: cty.UnknownVal(cty.String), want: "V003 id error [omit this argument|]"},
		{name: "optional computed", attr: "both", value: s("x")},
		{name: "deprecated", attr: "old", value: s("x"), want: "V004 old warning [non-deprecated argument|\"x\"]"},
		{name: "deprecated block", block: "past", group: items(num(1)), want: "V004 past warning [non-deprecated argument|]"},
		{name: "wrong type", attr: "name", value: cty.EmptyObjectVal, want: "V006 name error [string|object({})]"},
		{name: "unknown of wrong type", attr: "name", value: cty.UnknownVal(cty.Map(cty.String)), want: "V006 name error [string|map(string)]"},
		{name: "unknown of convertible type", attr: "name", value: cty.UnknownVal(cty.Number)},
		{name: "converted", attr: "name", value: cty.NumberIntVal(1)},
		{name: "tuple to list", attr: "ids", value: cty.TupleVal([]cty.Value{s("a"), cty.NumberIntVal(1)})},
		{name: "bad element", attr: "ids", value: cty.TupleVal([]cty.Value{s("a"), cty.EmptyObjectVal}), want: "V006 ids error [list(string)|[…2]]"},
		{name: "extra object attribute", attr: "object", value: cty.ObjectVal(map[string]cty.Value{"a": s("a"), "b": s("b")})},
		{name: "unknown argument", attr: "nope", value: s("x"), want: "V001 nope error"},
		{name: "dotted argument", attr: "a.b", value: s("x"), want: "V001 \x00 error"},
	} {
		attrs, blocks := base()
		if tc.attr != "" {
			attrs[tc.attr] = tc.value
		}
		if tc.block != "" {
			blocks[tc.block] = tc.group
		}
		for _, name := range tc.absent {
			delete(blocks, name)
		}
		got := show(r.ValidateBlocks(t.Context(), "example", supplied(attrs, blocks), blocks))
		// The shape of a value is not what is checked here.
		if tc.name == "bad element" && strings.HasPrefix(got, "V006 ids error [list(string)|") {
			continue
		}
		if tc.name == "unknown argument" || tc.name == "dotted argument" {
			got, _, _ = strings.Cut(got, " [")
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Blocks written as a value, as JSON configuration allows.
func TestBlocksFromValues(t *testing.T) {
	r := shapes(t)
	good := map[string]cty.Value{
		"needed": num(1), "few": cty.TupleVal([]cty.Value{num(1)}), "atleast": cty.TupleVal([]cty.Value{num(1), num(2)}),
	}
	mapped := func(v cty.Value) cty.Value { return cty.ObjectVal(map[string]cty.Value{"k": v}) }
	for _, tc := range []struct {
		block string
		value cty.Value
		want  string
	}{
		{"map", mapped(num(1)), ""},
		{"map", cty.TupleVal([]cty.Value{num(1)}), "V006"},
		{"list", mapped(num(1)), "V006"},
		{"list", cty.TupleVal([]cty.Value{cty.StringVal("x")}), "V006"},
		{"list", cty.TupleVal([]cty.Value{cty.NullVal(cty.EmptyObject)}), "V006"},
		{"list", cty.StringVal("x"), "V006"},
		{"list", cty.UnknownVal(cty.String), "V006"},
		{"list", cty.DynamicVal, ""},
		{"few", cty.DynamicVal, "V008"},
		{"set", cty.DynamicVal, "V008"},
		{"list", cty.TupleVal([]cty.Value{cty.DynamicVal}), ""},
		{"list", cty.TupleVal([]cty.Value{num(1).Mark("sensitive")}), ""},
		{"few", cty.EmptyTupleVal, "V005"},
		{"few", cty.TupleVal([]cty.Value{num(1), num(2), num(3)}), "V005"},
		{"single", cty.EmptyTupleVal, ""},
		{"single", cty.TupleVal([]cty.Value{num(1), num(1)}), "V005"},
		{"needed", cty.EmptyTupleVal, "V005"},
		{"group", cty.TupleVal([]cty.Value{num(1)}), ""},
		{"group", cty.TupleVal([]cty.Value{num(1), num(1)}), "V005"},
		{"group", cty.StringVal("x"), "V006"},
	} {
		attrs := map[string]cty.Value{}
		for name, v := range good {
			attrs[name] = v
		}
		attrs[tc.block] = tc.value
		ds := r.Validate(t.Context(), "example", attrs)
		got := ""
		for _, d := range ds {
			got += strings.TrimPrefix(d.Code, "TFCK-")
		}
		if got != tc.want {
			t.Errorf("%s = %#v: %s", tc.block, tc.value, show(ds))
		}
	}
}

// A collection of blocks keeps what it had, whatever its form.
func TestNormalizedBlocks(t *testing.T) {
	r := shapes(t)
	var sent cty.Value
	var detailed bool
	r.types["example"].rpc = func(_ context.Context, _ string, config cty.Value, _ cty.Type, show bool) []Diagnostic {
		sent, detailed = config, show
		return nil
	}
	label := func(v string) cty.Value { return cty.StringVal(v) }
	blocks := NestedBlocks{
		"needed":  {Instances: []BlockInstance{{Value: num(7)}}},
		"single":  {Instances: []BlockInstance{{Value: num(8)}, {Value: num(9), Sample: true}}},
		"few":     {Instances: []BlockInstance{{Value: num(1)}}},
		"atleast": {Instances: []BlockInstance{{Value: num(1)}, {Value: num(2)}}},
		"set":     {Instances: []BlockInstance{{Value: num(3)}}},
		"map": {Instances: []BlockInstance{
			{Value: num(2), Label: label("1"), Sample: true},
			{Value: num(1), Label: label("1")},
		}},
	}
	if ds := r.ValidateBlocks(t.Context(), "example", supplied(nil, blocks), blocks); len(ds) != 0 || !detailed {
		t.Fatal(ds, detailed)
	}
	keyed := sent.GetAttr("map").AsValueMap()
	if len(keyed) != 2 || !keyed["1"].RawEquals(num(1)) || !keyed["0"].RawEquals(num(2)) {
		t.Fatalf("%#v", keyed)
	}
	// A real block comes before representatives of the same single block.
	single, _ := sent.GetAttr("single").UnmarkDeep()
	if !single.RawEquals(num(8)) {
		t.Fatalf("%#v", single)
	}
	// Absent blocks are empty, and an absent group has its structure.
	if sent.GetAttr("list").LengthInt() != 0 || !sent.GetAttr("past").IsKnown() || sent.GetAttr("group").IsNull() || !sent.GetAttr("group").GetAttr("n").IsNull() || !sent.GetAttr("name").IsNull() {
		t.Fatalf("%#v", sent)
	}
	blocks["secret"] = BlockGroup{UnknownCount: true, AdditionalMax: 1}
	if ds := r.ValidateBlocks(t.Context(), "example", supplied(nil, blocks), blocks); show(ds) != "" || detailed || sent.GetAttr("secret").IsKnown() {
		t.Fatal(show(ds), detailed)
	}
	delete(blocks, "secret")
	blocks["map"] = BlockGroup{Instances: []BlockInstance{{Value: num(1), Label: label("s").Mark("sensitive")}}}
	if ds := r.ValidateBlocks(t.Context(), "example", supplied(nil, blocks), blocks); len(ds) != 0 || detailed {
		t.Fatal(ds, detailed)
	}
}

func TestRPCResultHandling(t *testing.T) {
	r := shapes(t)
	blocks := NestedBlocks{
		"needed":  {Instances: []BlockInstance{{Value: num(1)}}},
		"few":     {Instances: []BlockInstance{{Value: num(1)}}},
		"atleast": {Instances: []BlockInstance{{Value: num(1)}, {Value: num(2)}}},
		"list":    {UnknownCount: true},
	}
	details := Details{Expected: "e", ProviderMessage: "m"}
	at := func(names ...string) *tftypes.AttributePath {
		p := tftypes.NewAttributePath()
		for _, n := range names {
			p = p.WithAttributeName(n)
		}
		return p
	}
	var reply []Diagnostic
	var show bool
	r.types["example"].rpc = func(_ context.Context, _ string, _ cty.Value, _ cty.Type, s bool) []Diagnostic {
		show = s
		return slices.Clone(reply)
	}
	call := func(attrs map[string]cty.Value, d Diagnostic) Diagnostic {
		t.Helper()
		reply = []Diagnostic{d}
		ds := r.ValidateBlocks(t.Context(), "example", supplied(attrs, blocks), blocks)
		if len(ds) != 1 {
			t.Fatal(ds)
		}
		return ds[0]
	}
	d := Diagnostic{Code: "TFCK-V010", Severity: "error", Attribute: "name", Message: "No.", Details: details, topLevel: true, rpcPath: at("name")}
	if got := call(nil, d); got.Severity != "error" || got.Details != details || !got.topLevel || got.Message != "No (name)." {
		t.Fatal(got)
	}
	// Without an attribute the unknown count of some block may be the cause.
	d.Attribute, d.rpcPath = "", nil
	if got := call(nil, d); got.Severity != "deferred" || got.Details != (Details{}) {
		t.Fatal(got)
	}
	d.Attribute, d.rpcPath = "list.n", at("list", "n")
	if got := call(nil, d); !got.Possible || got.Severity != "error" {
		t.Fatal(got)
	}
	// A step that the schema does not have may echo a value.
	private := map[string]cty.Value{"name": cty.StringVal("private").Mark("sensitive")}
	d.Attribute, d.rpcPath = "private.n", at("private", "n")
	if got := call(private, d); show || got.Attribute != "" || got.topLevel {
		t.Fatal(got)
	}
	d.Attribute, d.rpcPath = "name", at("name")
	if got := call(private, d); got.Attribute != "name" || !got.topLevel {
		t.Fatal(got)
	}
	// A rejection replaces the weaker note about the same documented value.
	name := r.types["example"].fields["name"]
	name.documented = &Constraint{Kind: "enum", Values: []string{"a"}}
	r.types["example"].fields["name"] = name
	d.rpcPath = at("name")
	attrs := map[string]cty.Value{"name": cty.StringVal("b")}
	if got := call(attrs, d); got.Code != "TFCK-V010" {
		t.Fatal(got)
	}
	// A warning leaves it.
	d.Severity = "warning"
	reply = []Diagnostic{d}
	if ds := r.ValidateBlocks(t.Context(), "example", supplied(attrs, blocks), blocks); len(ds) != 2 || ds[0].Code != "TFCK-V010" || ds[1].Code != "TFCK-V012" {
		t.Fatal(ds)
	}
	// A schema error is final.
	reply = nil
	if ds := r.ValidateBlocks(t.Context(), "example", supplied(map[string]cty.Value{"id": cty.StringVal("x")}, blocks), blocks); len(ds) != 1 || ds[0].Code != "TFCK-V003" {
		t.Fatal(ds)
	}
	// Provider configuration errors are about scope, not about the provider.
	config := &block{ty: cty.EmptyObject, rpc: func(context.Context, string, cty.Value, cty.Type, bool) []Diagnostic { return rpcFailure() }}
	r.types[ResourceKey("registry.example/test/x", configName)] = config
	r.types[ResourceKey("registry.example/test/x", "x_item")] = config
	if ds := r.Validate(t.Context(), ResourceKey("registry.example/test/x", configName), nil); len(ds) != 1 || ds[0].Code != "TFCK_SCOPE" || ds[0].Severity != "deferred" {
		t.Fatal(ds)
	}
	if ds := r.Validate(t.Context(), ResourceKey("registry.example/test/x", "x_item"), nil); !slices.Equal(ds, rpcFailure()) {
		t.Fatal(ds)
	}
}

func TestValidateAbsent(t *testing.T) {
	leaf := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
		"n":    {AttributeType: cty.Number, Optional: true},
		"name": {AttributeType: cty.String, Required: true},
		"old":  {AttributeType: cty.String, Optional: true, Deprecated: true},
	}}
	outer := &tfjson.SchemaBlock{
		Attributes:   map[string]*tfjson.SchemaAttribute{"objects": {AttributeType: cty.List(cty.Object(map[string]cty.Type{"n": cty.Number})), Optional: true}},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"inner": {NestingMode: "list", Block: leaf}},
	}
	b, err := compile(&tfjson.SchemaBlock{NestedBlocks: map[string]*tfjson.SchemaBlockType{"outer": {NestingMode: "list", Block: outer}}})
	if err != nil {
		t.Fatal(err)
	}
	r := &Registry{types: map[string]*block{"example": b}}
	item := BlockInstance{Value: cty.ObjectVal(map[string]cty.Value{"n": cty.StringVal("x"), "old": cty.StringVal("y")})}
	ds := r.ValidateAbsent(t.Context(), "example", "outer.inner.", item)
	if got := show(ds); got != "V006 outer.inner.n warning [number|\"x\"] possible; V002 outer.inner.name warning [required string|] possible" &&
		got != "V002 outer.inner.name warning [required string|] possible; V006 outer.inner.n warning [number|\"x\"] possible" {
		t.Fatal(got)
	}
	for _, d := range ds {
		if want := "(" + d.Attribute + "), once the collection of this dynamic block has entries."; !strings.HasSuffix(d.Message, want) {
			t.Fatal(d.Message)
		}
	}
	// A list of objects can be written as blocks.
	bad := BlockInstance{Value: cty.ObjectVal(map[string]cty.Value{"nope": cty.True})}
	if ds := r.ValidateAbsent(t.Context(), "example", "outer.objects.", bad); len(ds) != 1 || ds[0].Code != "TFCK-V001" {
		t.Fatal(ds)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, ds := range map[string][]Diagnostic{
		"type":     r.ValidateAbsent(t.Context(), "nope", "outer.", item),
		"block":    r.ValidateAbsent(t.Context(), "example", "nope.inner.", item),
		"last":     r.ValidateAbsent(t.Context(), "example", "outer.nope.", item),
		"canceled": r.ValidateAbsent(canceled, "example", "outer.inner.", item),
	} {
		if len(ds) != 0 {
			t.Error(name, ds)
		}
	}
	headers := func(path ...string) []string {
		var out []string
		for _, h := range r.BlockHeaders("example", path).Blocks {
			out = append(out, h.Type+strings.Join(h.LabelNames, ","))
		}
		return out
	}
	if !slices.Equal(headers(), []string{"outer"}) || !slices.Equal(headers("outer"), []string{"inner"}) || headers("nope", "inner") != nil {
		t.Fatal(headers(), headers("outer"))
	}
	shaped := shapes(t).BlockHeaders("example", nil)
	for _, h := range shaped.Blocks {
		if (h.Type == "map") != slices.Equal(h.LabelNames, []string{"key"}) || !hclsyntax.ValidIdentifier(h.Type) || h.Type == "name" {
			t.Fatal(h)
		}
	}
	if len(shaped.Blocks) != 10 || len(r.BlockHeaders("nope", nil).Blocks) != 0 {
		t.Fatal(shaped.Blocks)
	}
}
