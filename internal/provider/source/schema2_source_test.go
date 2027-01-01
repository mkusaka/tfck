package source

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/testutil"
	"golang.org/x/mod/module"
)

func TestSourceCandidateAgreement(t *testing.T) {
	files := map[string]string{
		"service/item_a.go": `package service
var _ = "example_item"
var _ = struct{ A *schema.Schema }{A: &schema.Schema{Optional:true, Default:"not an argument"}}
var _ = map[string]*schema.Schema{
    "shared": {Optional:true, Default:"stable", ForceNew:true},
    "a": {Optional:true, Default:"a", ForceNew:true},
    "choice": {Optional:true, Elem: ambiguous()},
    "nested": {Optional:true, Elem: &schema.Resource{Schema:map[string]*schema.Schema{
        "same": {Optional:true, ForceNew:true},
        "only_a": {Optional:true, ForceNew:true},
        "computed": {Computed:true, ForceNew:true},
        "ignored": {},
    }, Other: map[string]*schema.Schema{"not_schema":{Optional:true,ForceNew:true}}}},
}
func ambiguous() *schema.Resource { register(); return &schema.Resource{Schema:map[string]*schema.Schema{"uncertain": {Optional:true,ForceNew:true}}} }
`,
		"service/item_b.go": `package service
var _ = "example_item"
var _ = map[string]*schema.Schema{
    "shared": {Optional:true, Default:"stable", ForceNew:true},
    "b": {Optional:true, Default:"b", ForceNew:true},
    "choice": {Optional:true, Elem: unknown()},
    "nested": {Optional:true, Elem: &schema.Resource{Schema:map[string]*schema.Schema{
        "same": {Optional:true, ForceNew:true},
        "only_b": {Optional:true, ForceNew:true},
    }}},
}
`,
		"registered/register.go": `package registered
var _ = "example_known"
`,
		"registered/other/known.go": `package other
var _ = map[string]*schema.Schema{"name": {Optional:true, Default:"from registered package"}}
`,
		"unrelated/register.go": `package unrelated
var _ = "example_other"
`,
		"unrelated/other/known.go": `package other
var _ = map[string]*schema.Schema{"name": {Optional:true, Default:"not for known"}}
`,
		"unnamed/exact.go": `package unnamed
var _ = map[string]*schema.Schema{
 "a": {Optional:true, Default:1}, "b": {Optional:true, Default:2}, "c": {Optional:true, Default:3},
 "d": {Optional:true, Default:4}, "e": {Optional:true, Default:5}, "f": {Optional:true, Default:6},
 "g": {Optional:true, Default:7}, "h": {Optional:true, Default:8}, "i": {Optional:true, Default:9},
}
`,
	}
	got, partial, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{
		"example_item":  {"a", "b", "shared", "choice", "nested"},
		"example_known": {"name"},
		"example_exact": {"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"},
	}, nil)
	want := map[string]Facts{
		"example_item":  {Replace: []string{"nested.same", "shared"}, Defaults: map[string]string{"shared": `"stable"`, "choice": "", "nested": ""}},
		"example_known": {Defaults: map[string]string{"name": `"from registered package"`}},
		"example_exact": {Defaults: map[string]string{"a": "1", "b": "2", "c": "3", "d": "4", "e": "5", "f": "6", "g": "7", "h": "8", "i": "9"}},
	}
	if err != nil || partial || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %t, %v; want %+v", got, partial, err, want)
	}
}

func TestStructsAreNotResourceSchemas(t *testing.T) {
	files := map[string]string{
		"item.go": `package example
const Name = "name"
var _ = "example_item"
var _ = struct{ Name schema.Schema }{Name: schema.Schema{Optional:true, ForceNew:true, Default:"not a resource"}}
`,
	}
	got, partial, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"example_item": {"name"}}, nil)
	if err != nil || partial || len(got) != 0 {
		t.Fatalf("struct literal was used as a schema: %+v, %t, %v", got, partial, err)
	}
}

func TestSourceIgnoresAmbiguousHelpers(t *testing.T) {
	files := map[string]string{"example.go": `package example
import "` + validationPackage + `"
const A, B = "a", "b"
const Next = iota
const Last
var unrelated = 0
var _ = "example_item"
var _ = map[string]*schema.Schema{
  A: choices(), B: {Optional:true, ForceNew:false},
  "blackbox": {Optional:true, Elem: absent()},
  "assembly": {Optional:true, Elem: assembly()},
  "sideeffect": {Optional:true, Elem: sideeffect()},
  "two": {Optional:true, Elem: two()},
  "nested": {Optional:true, Elem: &schema.Resource{
    Schema: map[string]*schema.Schema{"ok": {Type:schema.TypeString, ForceNew:true}, "output":{Computed:true, ForceNew:true}, "not_field":{}, unresolved: {Optional:true, ForceNew:true}},
    Unrelated: map[string]*schema.Schema{"false": {Optional:true,ForceNew:true}},
  }},
}
func choices() *schema.Schema {
  if choose {
    return &schema.Schema{Optional:true, Type:schema.TypeString, ValidateFunc:validation.StringIsNotEmpty, ConflictsWith:[]string{"b"}, Elem:&schema.Resource{Schema:map[string]*schema.Schema{"left":{Optional:true, ForceNew:true}}}}
  }
  return &schema.Schema{Optional:true, Type:schema.TypeString}
}
func assembly() *schema.Resource
func sideeffect() { run() }
func two() (*schema.Resource, error) { return &schema.Resource{Schema:map[string]*schema.Schema{"invalid":{Optional:true,ForceNew:true}}}, nil }
`}
	got, partial, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"example_item": {"a", "b", "blackbox", "assembly", "sideeffect", "two", "nested"}}, nil)
	want := Facts{Replace: []string{"nested.ok"}, Defaults: map[string]string{"a": "", "b": "", "blackbox": "", "assembly": "", "sideeffect": "", "two": "", "nested": ""}}
	if err != nil || partial || !reflect.DeepEqual(got["example_item"], want) {
		t.Fatalf("got %+v, %t, %v; want %+v", got, partial, err, want)
	}
}

func TestValidatorDependencySelection(t *testing.T) {
	files := map[string]string{
		"go.mod": `module example.com/provider
require (
 example.com/deps/pkg v1.2.3
 example.com/deps v1.0.0
 example.com/other v1.0.0
 github.com/hashicorp/terraform-plugin-sdk/v2 v2.0.0
 example.com/provider/local v1.0.0
)
`,
		"local/values.go": `package local
const A = "local"
`,
		"vendor/vendor.go": `package vendor
import "example.com/other"
var _ = &schema.Schema{ForceNew:true, ValidateFunc:other.Validator}
`,
		"item.go": `package example
import ("example.com/deps/pkg"; "example.com/provider/local"; "example.com/other"; "` + validationPackage + `")
var _ = "example_item"
var _ = other.NotAValidator
var _ = struct{ Other any }{Other: other.Other}
var _ = map[string]*schema.Schema{"name":{Type:schema.TypeString, Optional:true, ValidateDiagFunc:validation.ToDiagFunc(validation.StringInSlice([]string{pkg.A,local.A}, false))}}
`,
	}
	fetch := func(_ context.Context, mod module.Version, dir string) (map[string][]byte, error) {
		if mod != (module.Version{Path: "example.com/deps/pkg", Version: "v1.2.3"}) || dir != "" {
			t.Errorf("unexpected fetch: %v %q", mod, dir)
			return nil, fmt.Errorf("unexpected dependency")
		}
		return map[string][]byte{"value.go": []byte(`package pkg; const A = "external"`)}, nil
	}
	got, partial, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"example_item": {"name"}}, fetch)
	want := []Limit{{Kind: "enum", Values: []string{"external", "local"}}}
	if err != nil || partial || !reflect.DeepEqual(got["example_item"].Limits["name"], want) {
		t.Fatalf("got %+v, %t, %v; want %+v", got, partial, err, want)
	}
}

func TestSourceMoreFilesAndDependenciesThanWorkers(t *testing.T) {
	previous := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })
	files := map[string]string{}
	var mod, decl, fields strings.Builder
	mod.WriteString("module example.com/provider\nrequire (\n")
	decl.WriteString("package example\nimport (\n\"" + validationPackage + "\"\n")
	var names []string
	for i := range 65 {
		alias := fmt.Sprintf("dep%d", i)
		name := fmt.Sprintf("arg%d", i)
		fmt.Fprintf(&mod, "example.com/%s v1.0.0\n", alias)
		fmt.Fprintf(&decl, "%s \"example.com/%s\"\n", alias, alias)
		fmt.Fprintf(&fields, "%q: {Type:schema.TypeString, Optional:true, ValidateFunc:validation.StringInSlice(%s.Values,false)},\n", name, alias)
		names = append(names, name)
		if i < 3 {
			files[fmt.Sprintf("support%d.go", i)] = "package example\n"
		}
	}
	decl.WriteString(")\nvar _ = \"example_item\"\nvar _ = map[string]*schema.Schema{\n" + fields.String() + "}\n")
	files["go.mod"], files["item.go"] = mod.String()+")\n", decl.String()
	fetch := func(_ context.Context, mod module.Version, _ string) (map[string][]byte, error) {
		return map[string][]byte{"values.go": fmt.Appendf(nil, "package dep; var Values = []string{%q}", mod.Path)}, nil
	}
	got, partial, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"example_item": names}, fetch)
	if err != nil || partial || len(got["example_item"].Limits) != len(names) {
		t.Fatalf("incomplete source: %d/%d limits, partial=%t, %v", len(got["example_item"].Limits), len(names), partial, err)
	}
	for i, name := range names {
		want := []Limit{{Kind: "enum", Values: []string{fmt.Sprintf("example.com/dep%d", i)}}}
		if limits := got["example_item"].Limits[name]; !reflect.DeepEqual(limits, want) {
			t.Errorf("%s: got %+v, want %+v", name, limits, want)
		}
	}
}

func TestDependenciesAndArchiveRejection(t *testing.T) {
	for _, text := range []string{"", "module", "require example.com/dep v1.0.0\n"} {
		if name, reqs := requirements([]byte(text)); name != "" || len(reqs) != 0 {
			t.Errorf("requirements(%q) = %q %v", text, name, reqs)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Read(ctx, testutil.SourceArchive(t, map[string]string{"go.mod": "module example.com/provider\n"}), nil, nil); err != errUnreadable {
		t.Fatalf("canceled read: %v", err)
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	tw := tar.NewWriter(z)
	if err := tw.WriteHeader(&tar.Header{Name: "tree/broken.go", Size: 24, Mode: 0600}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(tw, "package broken"); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(t.Context(), &buf, nil, nil); err != errUnreadable {
		t.Fatalf("truncated file: %v", err)
	}
}

func FuzzSourceArchive(f *testing.F) {
	f.Add([]byte("not gzip"), false)
	f.Add([]byte(`package p; var _ = map[string]*schema.Schema{"name":{Optional:true,ForceNew:true,Default:"small"}}`), true)
	f.Add([]byte(`package p; func f() { var _ = map[string]*schema.Schema{"name":{Optional:true,Elem:f()}} }`), true)
	f.Fuzz(func(t *testing.T, data []byte, wrap bool) {
		if len(data) > 2048 {
			return
		}
		var input io.Reader = bytes.NewReader(data)
		if wrap {
			input = testutil.SourceArchive(t, map[string]string{"item.go": string(data)})
		} else if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
			// Keep decompression work bounded even for highly compressed input.
			r, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return
			}
			n, err := io.Copy(io.Discard, io.LimitReader(r, 16384))
			r.Close()
			if err != nil || n == 16384 {
				return
			}
		}
		got, partial, err := Read(t.Context(), input, map[string][]string{"example_item": {"name"}}, nil)
		if partial || err != nil && got != nil || wrap && err != nil {
			t.Fatalf("inconsistent result: %+v, %t, %v", got, partial, err)
		}
		for resource, facts := range got {
			if resource != "example_item" {
				t.Fatalf("unexpected resource %q", resource)
			}
			for _, name := range facts.Replace {
				if name != "name" && !strings.HasPrefix(name, "name.") {
					t.Fatalf("unexpected replacement %q", name)
				}
			}
		}
	})
}

func FuzzModuleRequirements(f *testing.F) {
	for _, s := range []string{"module example.com/module\n", "module example.com/module\nrequire example.com/dependency v1.2.3\n", "require example.com/dependency v1.0.0\n", "module"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > 4096 {
			return
		}
		name, reqs := requirements([]byte(data))
		if name == "" && len(reqs) > 0 {
			t.Fatal("dependencies without a module")
		}
		for _, req := range reqs {
			if req.Path == "" || req.Version == "" {
				t.Fatalf("incomplete dependency: %+v", req)
			}
		}
	})
}
