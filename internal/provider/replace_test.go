package provider

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/zclconf/go-cty/cty"
)

func sourceArchive(t *testing.T, files map[string]string) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	w := tar.NewWriter(z)
	for name, text := range files {
		if err := w.WriteHeader(&tar.Header{Name: "provider-1.0/" + name, Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(text))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if w.Close() != nil || z.Close() != nil {
		t.Fatal("cannot write the archive")
	}
	return &out
}

func TestReplacingArguments(t *testing.T) {
	const module = "example.com/provider"
	files := map[string]string{
		"go.mod":         "module " + module + "\n",
		"names/names.go": "package names\nconst AttrName = \"name\"\n",
		"helper/helper.go": `package helper
func Location() *schema.Schema { return &schema.Schema{Type: schema.TypeString, Required: true, ForceNew: true} }
func Tags(forced bool) *schema.Schema {
	if forced { return &schema.Schema{Type: schema.TypeMap, Optional: true, ForceNew: true} }
	return &schema.Schema{Type: schema.TypeMap, Optional: true}
}`,
		"service/queue.go": `package service
import ("` + module + `/names"; "` + module + `/helper")
// @SDKResource("x_queue")
func queue() *schema.Resource {
	return &schema.Resource{Schema: map[string]*schema.Schema{
		names.AttrName: {Type: schema.TypeString, Required: true, ForceNew: true},
		"location": helper.Location(),
		"tags": helper.Tags(true),
		"delay": {Type: schema.TypeInt, Optional: true, Default: 30},
		"kind": {Type: schema.TypeString, Optional: true, ForceNew: forced},
		"rule": {Type: schema.TypeList, Optional: true, Elem: &schema.Resource{Schema: map[string]*schema.Schema{
			"delay": {Type: schema.TypeInt, Optional: true, ForceNew: true},
			"limit": {Type: schema.TypeInt, Optional: true, Default: 3},
			"target": targets(),
		}}},
	}}
}
func targets() *schema.Schema {
	return &schema.Schema{Type: schema.TypeList, Optional: true, Elem: target()}
}
func target() *schema.Resource {
	return &schema.Resource{Schema: map[string]*schema.Schema{"arn": helper.Location()}}
}
var _ = []string{"x_queue"}`,
		"service/queue_policy.go": `package service
var _ = "x_queue_policy"
func policy() map[string]*schema.Schema {
	return map[string]*schema.Schema{
		"name": {Type: schema.TypeString, Required: true},
		"policy": {Type: schema.TypeString, Required: true},
	}
}`,
		"framework/topic.go": `package framework
const typ = "x_topic"
func (r *topic) Schema() {
	resp.Schema = schema.Schema{Attributes: map[string]schema.Attribute{
		"name": schema.StringAttribute{Required: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()}},
		"mode": schema.StringAttribute{Optional: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIfConfigured()}},
		"size": schema.Int64Attribute{Optional: true, Computed: true, Default: int64default.StaticInt64(-5)},
	}}
}`,
		"other/derived.go": `package other
var _ = "x_derived"
func derived() map[string]*schema.Schema {
	s := map[string]*schema.Schema{"name": {Type: schema.TypeString, Required: true, ForceNew: true}, "size": {Type: schema.TypeInt, Optional: true, Default: 1}}
	for _, f := range s { f.Default = nil }
	return s
}`,
		"service/queue_data_source.go": "package service\nvar d = map[string]*schema.Schema{\"name\": {Type: 1, Required: true}}\nvar _ = \"x_queue\"\n",
		"service/broken.go":            "package service\nfunc {",
		"service/queue_diff.go":        "package service\nvar _ = \"x_queue\"\nconst attrRule = \"computed_rule\"\nfunc diff(d *schema.ResourceDiff) {\n\td.SetNew(\"options\", 1)\n\td.SetNew(attrRule, 1)\n\td.SetNewComputed(\"arn\")\n}\n",
	}
	got, _, err := sourceArguments(t.Context(), sourceArchive(t, files), map[string][]string{
		"x_queue":        {"name", "location", "tags", "delay", "kind", "rule"},
		"x_queue_policy": {"name", "policy"},
		"x_topic":        {"name", "mode", "size"},
		"x_derived":      {"name", "size"},
		"x_unknown":      {"name"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]ArgumentFacts{
		"x_queue":        {Replace: []string{"location", "name", "rule.delay", "rule.target.arn"}, Defaults: map[string]string{"name": "", "location": "", "tags": "", "delay": "30", "kind": "", "rule": "", "rule.limit": "3"}, Planned: []string{"computed_rule", "options"}},
		"x_queue_policy": {Defaults: map[string]string{"name": "", "policy": ""}},
		"x_derived":      {Replace: []string{"name"}, Defaults: map[string]string{}},
		"x_topic":        {Replace: []string{"name"}, Defaults: map[string]string{"name": "", "mode": "", "size": "-5"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, _, err := sourceArguments(t.Context(), bytes.NewReader([]byte("not an archive")), nil, nil); err == nil {
		t.Fatal("accepted a broken archive")
	}
}

func TestLimitsFromSource(t *testing.T) {
	const imports = "import (\"example.com/provider/verify\"; \"" + validationPackage + "\"; \"regexp\")\n"
	files := map[string]string{
		"go.mod": "module example.com/provider\n",
		"verify/verify.go": "package verify\nimport \"" + validationPackage + "\"\n" + `
const Small = "s"
var Sizes = []string{Small, "m"}
func Enum(values []string) schema.SchemaValidateFunc { return validation.StringInSlice(values, false) }
func Odd(values []string) schema.SchemaValidateFunc { check(values); return validation.StringInSlice(values, false) }
`,
		"service/disk.go": "package service\n" + imports + `
var _ = "x_disk"
var exactly = []string{"image", "snapshot"}
func disk() *schema.Resource {
	local := []string{"a"}
	return &schema.Resource{Schema: map[string]*schema.Schema{
		"size":     {Type: schema.TypeString, Optional: true, ValidateFunc: verify.Enum(verify.Sizes)},
		"kind":     {Type: schema.TypeString, Optional: true, ValidateFunc: validation.StringInSlice([]string{"A", "B"}, true)},
		"odd":      {Type: schema.TypeString, Optional: true, ValidateFunc: verify.Odd([]string{"a"})},
		"local":    {Type: schema.TypeString, Optional: true, ValidateFunc: verify.Enum(local)},
		"any":      {Type: schema.TypeString, Optional: true, ValidateFunc: validation.Any(validation.StringLenBetween(1, 2))},
		"name":     {Type: schema.TypeString, Optional: true, ConflictsWith: []string{"prefix"}, ValidateFunc: validation.All(validation.StringLenBetween(1, 8*8), validation.StringMatch(regexp.MustCompile("^a"), ""), unclear())},
		"prefix":   {Type: schema.TypeString, Optional: true, ConflictsWith: []string{"name"}},
		"port":     {Type: schema.TypeInt, Optional: true, ValidateFunc: validation.IsPortNumber},
		"days":     {Type: schema.TypeInt, Optional: true, ValidateFunc: validation.IntAtLeast(-1), RequiredWith: []string{"kind"}},
		"image":    {Type: schema.TypeString, Optional: true, ExactlyOneOf: exactly},
		"snapshot": {Type: schema.TypeString, Optional: true, ExactlyOneOf: exactly},
		"rule": {Type: schema.TypeList, Optional: true, Elem: &schema.Resource{Schema: map[string]*schema.Schema{
			"level": {Type: schema.TypeInt, Optional: true, ValidateFunc: validation.IntInSlice([]int{1, 2}), ConflictsWith: []string{"rule.0.other"}},
		}}},
	}}
}`,
	}
	names := []string{"size", "kind", "odd", "local", "any", "name", "prefix", "port", "days", "image", "snapshot", "rule"}
	got, _, err := sourceArguments(t.Context(), sourceArchive(t, files), map[string][]string{"x_disk": names}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]Constraint{
		"size":       {{Kind: "enum", Values: []string{"s", "m"}}},
		"kind":       {{Kind: "enum", Values: []string{"A", "B"}, IgnoreCase: true}, {Kind: "required_with", Fields: []string{"days"}}},
		"name":       {{Kind: "length_range", Min: 1, Max: 64}, {Kind: "regex", Pattern: "^a"}},
		"prefix":     {{Kind: "conflicts_with", Fields: []string{"name"}}},
		"port":       {{Kind: "integer_range", Min: 1, Max: 65535}},
		"days":       {{Kind: "integer_range", Min: -1, Max: math.MaxInt64}},
		"image":      {{Kind: "exactly_one_of", Fields: []string{"snapshot"}}},
		"rule.level": {{Kind: "enum", Values: []string{"1", "2"}}},
	}
	limits := got["x_disk"].Limits
	if name := limits["name"]; len(name) == 3 { // Either side of the pair can state it.
		want["name"], want["prefix"] = append(want["name"], Constraint{Kind: "conflicts_with", Fields: []string{"prefix"}}), nil
		delete(want, "prefix")
	}
	if one := limits["snapshot"]; one != nil {
		want["snapshot"] = []Constraint{{Kind: "exactly_one_of", Fields: []string{"image"}}}
		delete(want, "image")
	}
	for _, list := range []map[string][]Constraint{limits, want} {
		for _, cs := range list {
			slices.SortFunc(cs, func(a, b Constraint) int { return strings.Compare(a.Kind, b.Kind) })
		}
	}
	if !reflect.DeepEqual(limits, want) {
		t.Fatalf("got %+v\nwant %+v", limits, want)
	}
	attrs := map[string]*tfjson.SchemaAttribute{}
	for _, name := range names {
		attrs[name] = &tfjson.SchemaAttribute{AttributeType: cty.String, Optional: true}
	}
	attrs["port"].AttributeType, attrs["days"].AttributeType = cty.Number, cty.Number
	compiled, err := compile(&tfjson.SchemaBlock{Attributes: attrs})
	if err != nil {
		t.Fatal(err)
	}
	key := ResourceKey("registry.terraform.io/hashicorp/x", "x_disk")
	r := &Registry{types: map[string]*block{key: compiled}}
	r.WithSource(SourceFacts{Types: map[string]ArgumentFacts{key: got["x_disk"]}})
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
