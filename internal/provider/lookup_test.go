package provider

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/zclconf/go-cty/cty"
)

func mustCompile(t *testing.T, s *tfjson.SchemaBlock) *block {
	t.Helper()
	b, err := compile(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMissingTypeAndNames(t *testing.T) {
	const addressed, plain = "registry.example/test/addressed", "registry.terraform.io/hashicorp/plain"
	b := &block{}
	r := &Registry{
		types: map[string]*block{
			ConfigurationKey(addressed): b, ResourceKey(addressed, "addressed_item"): b, ResourceKey(addressed, "data.addressed_source"): b,
			ResourceKey(addressed, "action.addressed_go"): b, ResourceKey("registry.example/test/other", "addressed_itemx"): b,
		},
		plain:    map[string][]map[string]*block{"plain": {{"plain_item": b, "data.plain_source": b}}},
		bindings: map[string]string{"plain": plain},
	}
	for _, tc := range []struct {
		resource, suggestion string
		missing              bool
	}{
		{ResourceKey(addressed, "addressed_itme"), "addressed_item", true},
		{ResourceKey(addressed, "data.addressed_sourc"), "addressed_source", true},
		{ResourceKey(addressed, "action.addressed_g"), "addressed_go", true},
		{ResourceKey(addressed, "ephemeral.addressed_item"), "", true},
		{ResourceKey(addressed, "addressed_item"), "", false},
		{"plain_itm", "plain_item", true},
		{"data.plain_sorce", "plain_source", true},
		{"plain_item", "", false},
		{"terraform_dat", "", true},
		{ResourceKey("registry.example/test/unread", "unread_item"), "", false},
		{"bad name_item", "", false},
	} {
		if tc.resource == "terraform_dat" {
			r.types[ResourceKey(builtinTerraform, "terraform_data")] = b
			tc.suggestion = ""
		}
		got, missing := r.MissingType(tc.resource)
		if missing != tc.missing || tc.resource != "terraform_dat" && got.Suggestion != tc.suggestion {
			t.Error(tc.resource, got.Suggestion, missing)
		}
	}
	// An unbound name says nothing about the schema.
	r.bindings = nil
	if _, missing := r.MissingType("plain_itm"); missing {
		t.Error("unbound provider")
	}
}

func TestTypeNames(t *testing.T) {
	const address = "registry.terraform.io/hashicorp/x"
	b := &block{}
	r := &Registry{types: map[string]*block{
		ResourceKey(address, "x_b"): b, ResourceKey(address, "x_a"): b, ResourceKey(address, "data.x_d"): b,
		ResourceKey(address, "action.x_act"): b, ResourceKey(address, ""): b, ResourceKey(address, "ephemeral.x_token"): b,
	}}
	for kind, want := range map[string][]string{
		"": {"x_a", "x_b"}, "data": {"x_d"}, "ephemeral": {"x_token"}, "action": {"x_act"},
	} {
		if got := r.TypeNames(kind); !slices.Equal(got, want) {
			t.Error(kind, got, want)
		}
	}
}

func TestPlainProviderBinding(t *testing.T) {
	const a, b = "registry.terraform.io/hashicorp/x", "registry.terraform.io/other/x"
	item, other := &block{deprecated: true}, &block{}
	group := map[string]*block{"x_item": item}
	r := &Registry{types: map[string]*block{}, plain: map[string][]map[string]*block{"x": {group}}}
	if !r.NeedsProviderSources() || (&Registry{}).NeedsProviderSources() {
		t.Fatal("sources are needed for plain executables only")
	}
	if r.schema("x_item") != item || r.schema(ResourceKey(b, "x_item")) != item || r.schema("x_none") != nil {
		t.Fatal("an unbound executable serves any address")
	}
	if r.schema(ConfigurationKey(a)) != nil {
		t.Fatal("an unbound executable has no configuration")
	}
	// Two unbound candidates are ambiguous.
	r.plain["y"] = []map[string]*block{{"x_item": other}}
	if r.schema("x_item") != nil {
		t.Fatal("ambiguous type")
	}
	delete(r.plain, "y")
	view, err := r.WithProviderSources(map[string]bool{a: true, "registry.terraform.io/hashicorp/absent": true})
	if err != nil || view.schema("x_item") != item || view.bindings["x"] != a || len(view.bindings) != 1 || r.bindings != nil {
		t.Fatal(view, err)
	}
	if view.schema(ResourceKey(b, "x_item")) != nil {
		t.Fatal("a bound executable serves its address only")
	}
	// Two addresses of one name leave it unbound.
	view, err = r.WithProviderSources(map[string]bool{a: true, b: true})
	if err != nil || view.bindings["x"] != "" || view.schema("x_item") != item {
		t.Fatal(view, err)
	}
	r.attached = map[string]bool{a: true}
	if _, err := r.WithProviderSources(map[string]bool{a: true}); err != ErrDuplicateProvider {
		t.Fatal(err)
	}
	if _, err := r.WithProviderSources(map[string]bool{b: true}); err != nil {
		t.Fatal(err)
	}
	r.attached = nil
	r.plain["x"] = append(r.plain["x"], group)
	if _, err := r.WithProviderSources(map[string]bool{a: true}); err != ErrDuplicateProvider {
		t.Fatal(err)
	}
	// A live addressed schema wins over a bound executable.
	live := &block{rpc: func(context.Context, string, cty.Value, cty.Type, bool) []Diagnostic { return nil }}
	view.bindings = map[string]string{"x": a}
	view.types = map[string]*block{ResourceKey(a, "x_item"): live}
	if view.schema("x_item") != live || !view.HasRPC("x_item") || view.HasRPC("x_none") {
		t.Fatal("expected the live schema")
	}
}

func TestSourceLimitsInRegistry(t *testing.T) {
	const address = "registry.terraform.io/hashicorp/x"
	key := ResourceKey(address, "x_item")
	leaf := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"level": {AttributeType: cty.String, Optional: true}}}
	compiled := mustCompile(t, &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"name": {AttributeType: cty.String, Optional: true}, "secret": {AttributeType: cty.String, Optional: true, Sensitive: true},
			"other": {AttributeType: cty.String, Optional: true}, "ro": {AttributeType: cty.String, Computed: true},
			"old": {AttributeType: cty.String, Optional: true, Deprecated: true}, "size": {AttributeType: cty.Number, Optional: true, Description: "Between 1 and 5."},
			"mode":    {AttributeType: cty.String, Optional: true, Description: "Valid values are `a` and `b`."},
			"domains": {AttributeType: cty.List(cty.Object(map[string]cty.Type{"n": cty.String})), Computed: true},
			"names":   {AttributeType: cty.List(cty.String), Computed: true},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"rule": {NestingMode: "list", Block: leaf}, "req": {NestingMode: "list", Block: leaf, MinItems: 1}},
	})
	enum := []Constraint{{Kind: "enum", Values: []string{"A"}}}
	limits := map[string][]source.Limit{
		"name": {{Kind: "enum", Values: []string{"A"}}}, "rule.level": {{Kind: "enum", Values: []string{"A"}}},
		"secret": {{Kind: "enum", Values: []string{"s"}}, {Kind: "conflicts_with", Fields: []string{"name"}}},
		"other":  {{Kind: "regex", Pattern: "("}, {Kind: "conflicts_with", Fields: []string{"rule"}}, {Kind: "exactly_one_of", Fields: []string{"gone"}}},
		"mode":   {{Kind: "regex", Pattern: "^m"}},
	}
	facts := source.Facts{Limits: limits, Defaults: map[string]string{"name": `"d"`}, Replace: []string{"rule.level"}, Planned: []string{"names"}}
	r := &Registry{types: map[string]*block{key: compiled}}
	for name, want := range map[string]bool{"domains": true, "names": false, "ro": false, "rule": true, "nope": false} {
		if r.KnownInPlan(key, name) != want {
			t.Error("without source only collections of objects are assumed known", name)
		}
	}
	if r.KnownInPlan("nope", "domains") {
		t.Error("unknown type")
	}
	r.WithSource(SourceFacts{Types: map[string]source.Facts{key: facts}, Versions: map[string]string{address: "1.0.0"}})
	if !r.KnownInPlan(key, "names") || r.KnownInPlan(key, "domains") {
		t.Fatal("the source says what is planned")
	}
	b := r.schema(key)
	if b == compiled || r.schema(key) != b || len(compiled.fields["name"].limits) != 0 || compiled.groups != nil {
		t.Fatal("limits are added to one cached copy")
	}
	// Groups with an unknown member stay behind, and a bad pattern too.
	if len(b.groups) != 2 || len(b.groups["other"]) != 1 || len(b.groups["secret"]) != 1 || len(b.fields["other"].limits) != 0 || len(b.fields["mode"].limits) != 1 {
		t.Fatal(b.groups, b.fields["other"].limits)
	}
	if got := r.Limits(key, "name"); !reflect.DeepEqual(got, enum) {
		t.Fatal(got)
	}
	if got := r.Limits(key, "rule.level"); !reflect.DeepEqual(got, enum) {
		t.Fatal(got)
	}
	for path, want := range map[string]int{"secret": 0, "nope": 0, "size": 1, "mode": 1, "rule": 0, "rule.nope": 0, "other": 0} {
		if got := r.Limits(key, path); len(got) != want {
			t.Error(path, got)
		}
	}
	r.rules = map[string]map[string][]Constraint{r.catalogKey(key): {"name": {{Kind: "enum", Values: []string{"c"}}}}}
	if got := r.Limits(key, "name"); len(got) != 1 || got[0].Values[0] != "c" {
		t.Fatal(got)
	}
	r.rules = nil
	for path, want := range map[string]cty.Type{"name": cty.String, "rule.level": cty.String, "size": cty.Number, "nope": cty.DynamicPseudoType, "nope.level": cty.DynamicPseudoType, "name.level": cty.DynamicPseudoType} {
		if got := r.FieldType(key, path); got != want {
			t.Error(path, got)
		}
	}
	if r.FieldType("nope", "name") != cty.DynamicPseudoType {
		t.Fatal("unknown type")
	}
	attrs := map[string]cty.Value{"secret": cty.StringVal("x"), "name": cty.StringVal("b")}
	ds := r.Validate(t.Context(), key, attrs)
	for _, d := range ds {
		if d.Attribute == "secret" && d.Actual != "" {
			t.Fatal("echoed a sensitive value", d)
		}
	}
	if !slices.ContainsFunc(ds, func(d Diagnostic) bool { return d.Code == "TFCK-V007" && d.Attribute == "name" && d.Actual == `"b"` }) {
		t.Fatal(ds)
	}
	fields := r.Fields(key, nil)
	var names []string
	byName := map[string]Field{}
	for _, f := range fields {
		names = append(names, f.Name)
		byName[f.Name] = f
	}
	// Computed-only and deprecated fields are not offered.
	if !slices.Equal(names, []string{"mode", "name", "other", "req", "rule", "secret", "size"}) {
		t.Fatal(names)
	}
	name, size := byName["name"], byName["size"]
	if name.Default != `"d"` || !slices.Equal(name.Values, []string{"A"}) || name.Limit != "do not set secret together with any of name" || byName["rule"].Limit != "do not set other together with any of rule" || name.Required || name.Block || name.Replaces ||
		size.Limit == "" || !byName["rule"].Block || byName["rule"].Required || !byName["req"].Required {
		t.Fatalf("%+v %+v %+v", name, size, byName)
	}
	inner := r.Fields(key, []string{"rule"})
	if len(inner) != 1 || inner[0].Name != "level" || !inner[0].Replaces {
		t.Fatalf("%+v", inner)
	}
	if r.Fields(key, []string{"nope", "x"}) != nil || r.Fields("nope", nil) != nil {
		t.Fatal("unexpected fields")
	}
	if !r.PlainAttribute(key, "name") || r.PlainAttribute(key, "rule") || r.PlainAttribute(key, "domains") || !r.PlainAttribute(key, "names") || r.PlainAttribute(key, "nope") {
		t.Fatal("plain attributes")
	}
	// A live provider checks the limits itself.
	compiled.rpc = func(context.Context, string, cty.Value, cty.Type, bool) []Diagnostic { return nil }
	r.WithSource(SourceFacts{Types: map[string]source.Facts{key: facts}})
	if r.schema(key) != compiled {
		t.Fatal("changed a live schema")
	}
}

func TestEphemeralDiagnostics(t *testing.T) {
	attr := func(writeOnly bool) *tfjson.SchemaAttribute {
		return &tfjson.SchemaAttribute{AttributeType: cty.String, Optional: true, WriteOnly: writeOnly}
	}
	inner := &tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{"plain": attr(false), "token": attr(true)}}
	r := &Registry{types: map[string]*block{"x_item": mustCompile(t, &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{"name": attr(false), "password": attr(true),
			"nested":  {AttributeNestedType: &tfjson.SchemaNestedAttributeType{NestingMode: "single", Attributes: inner.Attributes}, Optional: true},
			"objects": {AttributeType: cty.List(cty.Object(map[string]cty.Type{"a": cty.String})), Optional: true}},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"rule": {NestingMode: "list", Block: inner}},
	})}}
	temp := cty.StringVal("t").Mark("ephemeral")
	object := func(plain, token cty.Value) cty.Value {
		return cty.ObjectVal(map[string]cty.Value{"plain": plain, "token": token})
	}
	ok := cty.StringVal("ok")
	item := func(v cty.Value, sample bool, source int) BlockInstance {
		return BlockInstance{Value: v, Sample: sample, Source: source}
	}
	for _, tc := range []struct {
		name   string
		attrs  map[string]cty.Value
		blocks NestedBlocks
		want   string
		source int
	}{
		{"plain argument", map[string]cty.Value{"name": temp, "nope": temp}, nil, "TFCK_EPHEMERAL name error", 0},
		{"write-only argument", map[string]cty.Value{"password": temp}, nil, "", 0},
		{"absent", map[string]cty.Value{"name": cty.NilVal, "password": cty.NilVal}, nil, "", 0},
		{"write-only inside", map[string]cty.Value{"nested": object(ok, ok).Mark("ephemeral")}, nil, "TFCK_EPHEMERAL nested error", 0},
		{"nested unknown", map[string]cty.Value{"nested": cty.UnknownVal(cty.Object(map[string]cty.Type{"plain": cty.String, "token": cty.String})).Mark("ephemeral")}, nil, "TFCK_EPHEMERAL nested error", 0},
		{"only write-only members", map[string]cty.Value{"nested": object(cty.NullVal(cty.String), temp)}, nil, "", 0},
		{"plain member", map[string]cty.Value{"nested": object(temp, temp)}, nil, "TFCK_EPHEMERAL nested error", 0},
		{"block", map[string]cty.Value{"rule": cty.DynamicVal}, NestedBlocks{"rule": {Instances: []BlockInstance{item(object(ok, temp), false, 3), item(object(temp, ok), true, 4)}}}, "TFCK_EPHEMERAL rule.plain error possible", 4},
		{"list of objects as blocks", map[string]cty.Value{"objects": cty.DynamicVal}, NestedBlocks{"objects": {Instances: []BlockInstance{item(cty.ObjectVal(map[string]cty.Value{"a": temp}), false, 7)}}}, "TFCK_EPHEMERAL objects.a error", 7},
		{"not a block", map[string]cty.Value{"name": cty.DynamicVal}, NestedBlocks{"name": {Instances: []BlockInstance{item(object(temp, temp), false, 1)}}}, "", 0},
	} {
		ds := r.EphemeralDiagnostics("x_item", tc.attrs, tc.blocks)
		if got := show(ds); got != tc.want || len(ds) == 1 && ds[0].Source != tc.source {
			t.Errorf("%s: %q %+v", tc.name, got, ds)
		}
	}
	if r.EphemeralDiagnostics("nope", map[string]cty.Value{"name": temp}, nil) != nil {
		t.Fatal("unknown type")
	}
}

func TestMarkSensitiveAndResults(t *testing.T) {
	secretChild := map[string]*tfjson.SchemaAttribute{
		"key":      {AttributeType: cty.String, Optional: true, Sensitive: true},
		"once":     {AttributeType: cty.String, Optional: true, WriteOnly: true},
		"computed": {AttributeType: cty.String, Computed: true},
		"plain":    {AttributeType: cty.String, Optional: true},
	}
	nested := func(mode tfjson.SchemaNestingMode) *tfjson.SchemaBlockType {
		return &tfjson.SchemaBlockType{NestingMode: mode, Block: &tfjson.SchemaBlock{Attributes: secretChild}}
	}
	r := &Registry{types: map[string]*block{"x_item": mustCompile(t, &tfjson.SchemaBlock{
		Attributes: map[string]*tfjson.SchemaAttribute{
			"id": {AttributeType: cty.String, Computed: true}, "name": {AttributeType: cty.String, Optional: true},
			"secret": {AttributeType: cty.String, Optional: true, Sensitive: true},
			"tags":   {AttributeType: cty.Map(cty.String), Optional: true, Computed: true},
		},
		NestedBlocks: map[string]*tfjson.SchemaBlockType{"single": nested("single"), "group": nested("group"), "list": nested("list"), "set": nested("set"), "map": nested("map")},
	})}}
	null, unknown, s := cty.NullVal(cty.String), cty.UnknownVal(cty.String), cty.StringVal
	object := func(values map[string]cty.Value) cty.Value {
		out := map[string]cty.Value{"key": null, "once": null, "computed": null, "plain": null}
		maps.Copy(out, values)
		return cty.ObjectVal(out)
	}
	written := object(map[string]cty.Value{"once": s("w"), "plain": s("p")})
	read := object(map[string]cty.Value{"computed": unknown, "plain": s("p")})
	partial := cty.ObjectVal(map[string]cty.Value{"plain": s("p")})
	for _, tc := range []struct {
		attr    string
		in, out cty.Value
	}{
		{"id", null, unknown}, {"id", s("x"), s("x")}, {"name", null, null}, {"name", cty.NumberIntVal(1), s("1")},
		{"name", cty.EmptyObjectVal, unknown}, {"name", cty.EmptyObjectVal.Mark("m"), unknown.Mark("m")},
		{"tags", cty.NullVal(cty.Map(cty.String)), cty.UnknownVal(cty.Map(cty.String))},
		{"nope", null, null},
		{"single", written, read},
		{"single", cty.TupleVal([]cty.Value{written}), read},
		{"single", cty.TupleVal([]cty.Value{written, written}), cty.UnknownVal(r.Type("x_item").AttributeType("single"))},
		{"single", partial, read},
		{"list", cty.TupleVal([]cty.Value{written}), cty.ListVal([]cty.Value{read})},
		{"list", cty.TupleVal([]cty.Value{partial}), cty.ListVal([]cty.Value{read})},
		{"set", cty.TupleVal([]cty.Value{partial}), cty.SetVal([]cty.Value{read})},
		{"map", cty.ObjectVal(map[string]cty.Value{"k": partial}), cty.MapVal(map[string]cty.Value{"k": read})},
		{"group", cty.ObjectVal(map[string]cty.Value{}), object(map[string]cty.Value{"computed": unknown})},
	} {
		got := r.ResultValue("x_item", tc.attr, tc.in)
		if !got.RawEquals(tc.out) {
			t.Errorf("%s %#v:\n got %#v\nwant %#v", tc.attr, tc.in, got, tc.out)
		}
	}
	if got := r.ResultValue("nope", "name", null); got != null {
		t.Fatal(got)
	}
	marked := func(v cty.Value) bool { return v.HasMark("sensitive") }
	if !marked(r.MarkSensitive("x_item", "secret", s("x"))) || marked(r.MarkSensitive("x_item", "name", s("x"))) || r.MarkSensitive("x_item", "secret", cty.NilVal) != cty.NilVal {
		t.Fatal("argument")
	}
	values := map[string]cty.Value{"key": s("k"), "plain": s("p")}
	check := func(name string, v cty.Value, path cty.Path) {
		t.Helper()
		got := r.MarkSensitive("x_item", name, v)
		at, err := path.Apply(got)
		if err != nil || !marked(at) || marked(got) {
			t.Errorf("%s: %#v %v", name, got, err)
		}
		plain, err := path[:len(path)-1].Copy().GetAttr("plain").Apply(got)
		if err == nil && marked(plain) {
			t.Errorf("%s: marked a plain value", name)
		}
	}
	item := object(values)
	at := cty.GetAttrPath("key")
	check("single", item, at)
	check("group", item, at)
	check("list", cty.ListVal([]cty.Value{item}), cty.IndexIntPath(0).GetAttr("key"))
	check("list", cty.TupleVal([]cty.Value{item}), cty.IndexIntPath(0).GetAttr("key"))
	check("set", cty.ListVal([]cty.Value{item}), cty.IndexIntPath(0).GetAttr("key"))
	check("map", cty.MapVal(map[string]cty.Value{"k": item}), cty.IndexStringPath("k").GetAttr("key"))
	check("map", cty.ObjectVal(map[string]cty.Value{"k": item}), cty.GetAttrPath("k").GetAttr("key"))
	check("single", cty.MapVal(map[string]cty.Value{"key": s("k")}), cty.IndexStringPath("key"))
	// What is unknown may hold secrets.
	if marks.Status(r.MarkSensitive("x_item", "list", cty.DynamicVal), "sensitive") == "" || marks.Status(r.MarkSensitive("x_item", "name", cty.DynamicVal), "sensitive") != "" {
		t.Fatal("unknown block")
	}
}

func TestDetailText(t *testing.T) {
	deep := cty.String
	for range 8 {
		deep = cty.List(deep)
	}
	if got := TypeName(deep); strings.Count(got, "list(") != 7 || !strings.Contains(got, "...") {
		t.Fatal(got)
	}
	var declared []string
	for _, k := range "ihgfedcba" {
		declared = append(declared, "arg_"+string(k))
	}
	if d := Names("arg", slices.Values(append(declared, "not valid"))); d.Expected != "arg_a, arg_b, arg_c, arg_d, arg_e, arg_f, arg_g, arg_h, ..." {
		t.Fatal(d.Expected)
	}
	if d := Names("arg", slices.Values(declared[1:])); strings.Contains(d.Expected, "...") {
		t.Fatal(d.Expected)
	}
	if got := TypeName(cty.Tuple([]cty.Type{cty.String, cty.Object(map[string]cty.Type{"a b": cty.Bool})})); got != "tuple([string, object({<redacted>=bool})])" {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		name       string
		candidates []string
		want       string
		ambiguous  bool
	}{
		{"name", []string{"nme", "other"}, "nme", false},
		{"name", []string{"nam", "nme"}, "", true},
		{"name", []string{"nam", "nam"}, "nam", false},
		{"name", []string{"nameab", "namea"}, "namea", false},
		{"name", []string{"completely_else"}, "", false},
		{"name", nil, "", false},
	} {
		got, ambiguous := ClosestMatch(tc.name, tc.candidates)
		if ambiguous != tc.ambiguous || !ambiguous && got != tc.want {
			t.Error(tc.name, tc.candidates, got, ambiguous)
		}
	}
	for source, want := range map[string]string{"hashicorp/aws": "registry.terraform.io/hashicorp/aws", "aws": "", "a/b/c/d": "", "": "", "example.com/a/b": "example.com/a/b"} {
		if got := SourceAddress(source); got != want {
			t.Error(source, got)
		}
	}
}
