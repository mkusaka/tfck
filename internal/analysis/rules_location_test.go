package analysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// A schema finding points at the text that has to change, and suggests a name
// only where replacing that text fixes it.
func TestProviderFindingLocations(t *testing.T) {
	schema := withFiles(t, Options{Root: t.TempDir()}, map[string]string{"schema.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"resource_schemas":{"example_item":{"block":{
		"attributes":{"name":{"type":"string","optional":true},"id":{"type":"string","computed":true},"old":{"type":"string","optional":true,"deprecated":true},
			"settings":{"nested_type":{"nesting_mode":"single","attributes":{"size":{"type":"number","optional":true},"kind":{"type":"string","required":true}}},"optional":true}},
		"block_types":{"part":{"nesting_mode":"list","block":{"attributes":{"name":{"type":"string","required":true}}}}}}}}}}}`})
	reg, err := provider.Load(schema.Root+"/schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body string
		want []string // "CODE line marked-text suggestion"
	}{
		{"nme = \"x\"", []string{"TFCK-V001 2 nme name"}},
		{"id = \"x\"", []string{"TFCK-V003 2 id "}},
		{"old = \"x\"", []string{"TFCK-V004 2 old "}},
		{"name = []", []string{"TFCK-V006 2 [] "}},
		{"part {\n nme = \"x\"\n }", []string{"TFCK-V001 3 nme name", "TFCK-V002 2 part "}},
		{"part {}", []string{"TFCK-V002 2 part "}},
		{"prt {}", []string{"TFCK-V001 2 prt "}},
		{"dynamic \"prt\" {\n for_each = [1]\n content {}\n }", []string{"TFCK-V001 2 dynamic \"prt\" "}},
		{"settings = { sise = 1, kind = \"a\" }", []string{"TFCK-V001 2 { sise = 1, kind = \"a\" } "}},
		{"settings = { size = 1 }", []string{"TFCK-V002 2 { size = 1 } "}},
		{"dynamic \"part\" {\n for_each = [1]\n content {\n name = []\n }\n }", []string{"TFCK-V006 5 [] "}},
		{"dynamic part {}", []string{"TFCK_DYNAMIC 2 dynamic part "}},
		{"dynamic \"part\" {\n for_each = []\n }", []string{"TFCK_DYNAMIC 2 dynamic \"part\" "}},
		{"dynamic \"part\" {\n content {}\n }", []string{"TFCK_DYNAMIC 2 dynamic \"part\" "}},
		{"dynamic \"part\" {\n for_each = null\n content {}\n }", []string{"TFCK_DYNAMIC 3 for_each = null "}},
		{"dynamic \"part\" {\n for_each = 1\n content {}\n }", []string{"TFCK_DYNAMIC 3 for_each = 1 "}},
		{"dynamic \"part\" {\n for_each = []\n iterator = \"a\" == 1\n content {}\n }", []string{"TFCK_DYNAMIC 2 dynamic \"part\" "}},
	} {
		src := "resource \"example_item\" \"a\" {\n " + tc.body + "\n}"
		opt := snapshot(t, src)
		opt.Provider = reg
		var got []string
		for _, d := range check(t, opt).Diagnostics {
			if d.Severity == "deferred" {
				continue
			}
			line := strings.Split(src, "\n")[d.Range.Line-1]
			end := len(line)
			if d.Range.EndLine == d.Range.Line {
				end = d.Range.EndColumn - 1
			}
			got = append(got, fmt.Sprintf("%s %d %s %s", d.Code, d.Range.Line, line[d.Range.Column-1:end], d.Suggestion))
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q:\n got %q\nwant %q", tc.body, got, tc.want)
		}
	}
}

// Argument paths inside an object can contain evaluated keys, which may come
// from the environment.
func TestProviderMessagesKeepEnvironmentKeysPrivate(t *testing.T) {
	schema := withFiles(t, Options{Root: t.TempDir()}, map[string]string{"schema.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"resource_schemas":{"example_item":{"block":{
		"attributes":{"tags":{"nested_type":{"nesting_mode":"map","attributes":{"n":{"type":"number","optional":true}}},"optional":true}}}}}}}}`})
	reg, err := provider.Load(schema.Root+"/schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_VAR_key", "hidden987")
	for _, field := range []string{"m = 1", "n = []"} {
		opt := snapshot(t, "variable \"key\" { type = string }\nresource \"example_item\" \"a\" {\n tags = { (var.key) = { "+field+" } }\n}")
		opt.Provider, opt.Concrete = reg, true
		r := check(t, opt)
		if len(r.Diagnostics) == 0 {
			t.Fatal("no finding for", field)
		}
		for _, d := range r.Diagnostics {
			if text := fmt.Sprintf("%+v", d); strings.Contains(text, "hidden987") {
				t.Error(text)
			}
		}
	}
}
