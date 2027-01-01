package analysis

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	hcljson "github.com/hashicorp/hcl/v2/json"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestDefaultTestDirectoryOwnership(t *testing.T) {
	const src = `run "check" {
  assert {
    condition = output.answer == 0
    error_message = "unexpected answer"
  }
}`
	root := languageTree(t, map[string]string{
		"main.tf":                  `output "answer" { value = 1 }`,
		"tests/main.tf":            `output "answer" { value = 0 }`,
		"tests/main.tftest.hcl":    src,
		"tests/.hidden.tftest.hcl": `run "hidden" { command = typo }`,
		"examples/main.tf":         `output "answer" { value = 1 }`,
		"examples/own.tftest.hcl":  src,
	})
	for dir, want := range map[string][]string{
		".": {"tests/main.tftest.hcl"}, "tests": nil, "examples": {"own.tftest.hcl"},
	} {
		var got []string
		for _, d := range check(t, Options{Root: filepath.Join(root, dir), Cases: true}).Diagnostics {
			if d.Code == "TFCK_TEST" {
				if !strings.Contains(d.Message, "assertion fails") {
					t.Errorf("unexpected finding in %s: %+v", dir, d)
				}
				got = append(got, d.Range.File)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", dir, got, want)
		}
	}
}

func FuzzTerraformTestFile(f *testing.F) {
	f.Add(`run "check" { command = plan }`, uint8(1), false)
	f.Add(`{"run":{"check":{"command":"apply"}}}`, uint8(7), true)
	f.Add("run \"check\" {\n assert {}\n}\n", uint8(0), false)
	f.Add(`{"variables":{"sample":3},"run":{"check":{"expect_failures":["var.sample"]}}}`, uint8(0), true)
	f.Fuzz(func(t *testing.T, src string, value uint8, json bool) {
		if len(src) > 2048 {
			t.Skip()
		}
		name := "example.tftest.hcl"
		generated := fmt.Sprintf("variables { sample = -1 }\nrun \"check\" {\n  command = plan\n  variables { sample = %d }\n}\n", value)
		parse := func(text string) (*hcl.File, hcl.Diagnostics) {
			return hclsyntax.ParseConfig([]byte(text), name, hcl.InitialPos)
		}
		if json {
			name = "example.tftest.json"
			generated = fmt.Sprintf(`{"variables":{"sample":-1},"run":{"check":{"command":"plan","variables":{"sample":%d}}}}`, value)
			parse = func(text string) (*hcl.File, hcl.Diagnostics) { return hcljson.Parse([]byte(text), name) }
		}
		s := &session{Options: Options{syntaxMemo: new(syntaxMemo)}, ctx: t.Context(), seen: map[string]bool{}, sources: map[string][]byte{}}
		m := &module{session: s, base: &hcl.EvalContext{}}
		f, ds := parse(generated)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		a := m.testRuns(name, []byte(generated), f.Body, map[string]input{})
		if !testFileName(name) || len(a) != 1 || !a[0].values["sample"].v.RawEquals(cty.NumberIntVal(int64(value))) || len(s.report.Diagnostics) > 0 {
			t.Fatalf("run-local input must override the file input: %+v, %+v", a, s.report.Diagnostics)
		}
		f, ds = parse(src)
		if ds.HasErrors() {
			return
		}
		content, _, _ := f.Body.PartialContent(testFileBody)
		for _, b := range content.Blocks {
			if b.Type == "run" && len(m.blocksOf(b.Body, "module")) != 0 {
				return // Alternate modules may resolve relative filesystem paths.
			}
		}
		for _, a := range m.testRuns(name, []byte(src), f.Body, map[string]input{}) {
			if !a.supplied || a.test.file != name || a.test.root != "" {
				t.Fatalf("bad run association: %+v", a)
			}
		}
	})
}

func FuzzJSONActionConfig(f *testing.F) {
	f.Add(`{"arg":1,"step":[{"n":2}]}`, uint8(2))
	f.Add(`{"step":true}`, uint8(0))
	f.Add(`{"dynamic":{"step":{}}}`, uint8(1))
	reg, err := provider.Load("testdata/language_schema.json", "")
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, src string, n uint8) {
		if len(src) > 2048 {
			t.Skip()
		}
		key := provider.ResourceKey("registry.terraform.io/hashicorp/ex", "action.ex_run")
		s := &session{Options: Options{Provider: reg, syntaxMemo: new(syntaxMemo)}, seen: map[string]bool{}, sources: map[string][]byte{}, ctx: t.Context(), budget: 100}
		m := &module{session: s, base: &hcl.EvalContext{}}
		f, ds := hcljson.Parse([]byte(fmt.Sprintf(`{"arg":1,"step":[{"n":%d}]}`, n)), "main.tf.json")
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		var sources []providerSource
		attrs, nested, complete := m.jsonActionConfig(f.Body, nil, bindings{}, &sources, key, nil)
		group := nested["step"].Instances
		if !complete || attrs["arg"] == nil || len(group) != 1 || group[0].Source != 1 || len(sources) != 1 || !group[0].Value.GetAttr("n").RawEquals(cty.NumberIntVal(int64(n))) {
			t.Fatalf("action lost the nested step: %+v", group)
		}
		if f, ds = hcljson.Parse([]byte(src), "main.tf.json"); !ds.HasErrors() {
			sources = nil
			_, nested, complete := m.jsonActionConfig(f.Body, nil, bindings{}, &sources, key, nil)
			if complete {
				for _, g := range nested {
					for _, item := range g.Instances {
						if item.Source < 1 || item.Source > len(sources) {
							t.Fatal("action lost its source location")
						}
					}
				}
			}
		}
	})
}
