package provider

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"reflect"
	"testing"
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
	}
	got, err := sourceArguments(t.Context(), sourceArchive(t, files), map[string][]string{
		"x_queue":        {"name", "location", "tags", "delay", "kind", "rule"},
		"x_queue_policy": {"name", "policy"},
		"x_topic":        {"name", "mode", "size"},
		"x_derived":      {"name", "size"},
		"x_unknown":      {"name"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]ArgumentFacts{
		"x_queue":        {[]string{"location", "name", "rule.delay", "rule.target.arn"}, map[string]string{"name": "", "location": "", "tags": "", "delay": "30", "kind": "", "rule": "", "rule.limit": "3"}},
		"x_queue_policy": {nil, map[string]string{"name": "", "policy": ""}},
		"x_derived":      {[]string{"name"}, map[string]string{}},
		"x_topic":        {[]string{"name"}, map[string]string{"name": "", "mode": "", "size": "-5"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, err := sourceArguments(t.Context(), bytes.NewReader([]byte("not an archive")), nil); err == nil {
		t.Fatal("accepted a broken archive")
	}
}
