package analysis

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func rest2Diagnostics(m *module, code string) []Diagnostic {
	var out []Diagnostic
	for _, d := range m.report.Diagnostics {
		if d.Code == code {
			out = append(out, d)
		}
	}
	return out
}

func TestRest2EscapePartition(t *testing.T) {
	m := rest2Module(t, Options{})
	source := `count = 2
input = "outer"
lifecycle {}
ordinary {}
_ {
  input = "duplicate"
  count = 17
  lifecycle {}
}
_ { discarded = true }
`
	body := rest2Body(t, "main.tf", source).(*hclsyntax.Body)
	m.sources["main.tf"] = []byte(source)
	meta, config := m.configBody(body, resourceMeta)
	attrs := attributes(config)
	if len(meta.Attributes) != 1 || meta.Attributes["count"] == nil || len(attrs) != 2 || attrs["input"] == nil || attrs["count"] == nil || len(blocks(config, "ordinary")) != 1 || len(blocks(config, "lifecycle")) != 1 {
		t.Fatalf("wrong metadata/config partition: %v / %v", meta, config)
	}
	for name, want := range map[string]cty.Value{"input": cty.StringVal("outer"), "count": cty.NumberIntVal(17)} {
		if got, ds := attrs[name].Expr.Value(nil); ds.HasErrors() || !got.RawEquals(want) {
			t.Errorf("config %s: %v, %s; want %v", name, got, ds, want)
		}
	}
	got := rest2Diagnostics(m, "TFCK_DUPLICATE")
	if len(got) != 2 || got[0].Range.Line != 10 || got[1].Range.Line != 6 || len(got[0].Related) != 1 || got[0].Related[0].Line != 5 || len(got[1].Related) != 1 || got[1].Related[0].Line != 2 {
		t.Errorf("duplicate locations: %+v", got)
	}
	m = rest2Module(t, Options{})
	body = rest2Body(t, "main.tf", "lifecycle \"bad\" {}\n_ {\n nested {}\n}\n").(*hclsyntax.Body)
	wrapped := m.wrapConfig(body, resourceMeta)
	if len(wrapped.Blocks) != 2 || wrapped.Blocks[0].Type != "lifecycle" || wrapped.Blocks[1].Type != "_" || len(wrapped.Blocks[1].Body.Blocks) != 1 || wrapped.Blocks[1].Body.Blocks[0].Type != "nested" || m.report.Errors != 1 {
		t.Errorf("wrapping did not retain blocks or diagnose the malformed header: %v %+v", wrapped.Blocks, m.report.Diagnostics)
	}
	body = rest2Body(t, "main.tf", "lifecycle {}\nordinary {}\n").(*hclsyntax.Body)
	wrapped = m.wrapConfig(body, resourceMeta)
	if len(wrapped.Blocks) != 2 || wrapped.Blocks[0].Type != "lifecycle" || wrapped.Blocks[1].Type != "_" || len(wrapped.Blocks[1].Body.Blocks) != 1 || wrapped.Blocks[1].Body.Blocks[0].Type != "ordinary" {
		t.Errorf("provider block was not isolated: %+v", wrapped.Blocks)
	}
	_, cfg := m.configBody(rest2Body(t, "main.tf", "lifecycle \"bad\" {}"), resourceMeta)
	if len(cfg.(*hclsyntax.Body).Blocks) != 0 {
		t.Error("malformed lifecycle block was passed to the provider")
	}
}

func TestRest2JSONEscape(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		m := rest2Module(t, Options{})
		const name = "main.tf.json"
		src := `{"count":1,"_":{"input":2}}`
		if duplicate {
			src = `{"count":1,"input":3,"_":{"input":2}}`
		}
		f, ds := hclparse.NewParser().ParseJSON([]byte(src), name)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		meta, config := m.configBody(f.Body, resourceMeta)
		attrs, errs := config.JustAttributes()
		if meta.Attributes["count"] == nil || len(attrs) != 1 || attrs["input"] == nil || errs.HasErrors() != duplicate || (m.report.Errors > 0) != duplicate {
			t.Errorf("duplicate=%t: meta=%v attrs=%v diags=%s report=%+v", duplicate, meta.Attributes, attrs, errs, m.report.Diagnostics)
		} else if !duplicate {
			if v, _ := attrs["input"].Expr.Value(nil); !v.RawEquals(cty.NumberIntVal(2)) {
				t.Errorf("escaped JSON input: %v", v)
			}
		}
	}
}

func TestRest2InstalledModuleMatch(t *testing.T) {
	root := languageTree(t, map[string]string{
		installedModules + "modules.json": `{"Modules":[
{"Key":"other","Source":"registry.terraform.io/acme/example/test","Version":"1.2.0","Dir":"other"},
{"Key":"m","Source":"acme/example/test","Version":"1.2.0","Dir":"../escape"},
{"Key":"m","Source":"acme/example/test","Version":"1.2.0","Dir":"bad:name"},
{"Key":"m","Source":"acme/example/test","Version":"0.9.0","Dir":"old"},
{"Key":"m","Source":"acme/different/test","Version":"1.2.0","Dir":"different"}]}`,
		ownInstalledModules + "modules.json": `{"Modules":[{"Key":"m","Source":"acme/example/test","Version":"1.2.0","Dir":"good"}]}`,
	})
	m := rest2Module(t, Options{Root: root})
	con := &hcl.Attribute{Expr: valuesExpr(t, `"~> 1.2.0"`)}
	if got := m.installedDir("m", "acme/example/test", con); got != "good" {
		t.Errorf("matched the wrong manifest entry: %q", got)
	}
	if got := m.installedDir("absent", "acme/example/test", nil); got != "" {
		t.Errorf("absent key matched %q", got)
	}
	for _, tc := range []struct{ source, want string }{
		{"acme/example/test", "registry.terraform.io/acme/example/test"},
		{"github.com/acme/example.git//sub?ref=v1", "git::https://github.com/acme/example.git//sub?ref=v1"},
		{"github.com/acme/example/sub", "github.com/acme/example/sub"},
	} {
		if got := installedSource(tc.source); got != tc.want {
			t.Errorf("installedSource(%q) = %q, want %q", tc.source, got, tc.want)
		}
	}
	for _, tc := range []struct {
		attr      cty.Value
		installed string
	}{
		{cty.UnknownVal(cty.String), "1.2.0"}, {cty.NullVal(cty.String), "1.2.0"}, {cty.NumberIntVal(1), "1.2.0"},
		{cty.StringVal(">= 1"), "not-semver"},
	} {
		attr := &hcl.Attribute{Expr: hcl.StaticExpr(tc.attr, hcl.Range{})}
		if installedVersion(attr, tc.installed) {
			t.Errorf("invalid version pair %v and %q matched", tc.attr, tc.installed)
		}
	}
	m.add("TFCK_COERCE", "info", "implicit conversion", hcl.Range{Filename: ownInstalledModules + "m/main.tf"})
	m.add("TFCK_COERCE", "info", "implicit conversion", hcl.Range{Filename: installedModules + "m/main.tf"})
	m.add("TFCK_COERCE", "info", "implicit conversion", hcl.Range{Filename: "m/main.tf"})
	if got := m.report.Diagnostics; len(got) != 1 || got[0].Range.File != "m/main.tf" {
		t.Errorf("installed advice was not suppressed: %+v", got)
	}
}

func TestRest2InputBoundaries(t *testing.T) {
	t.Setenv("TF_VAR_rest2_input", "x=y")
	t.Setenv("TF_VAR_rest2_undeclared", "absent")
	t.Setenv("REST2_PLAIN_INPUT", "not a Terraform input")
	for _, concrete := range []bool{false, true} {
		m := rest2Module(t, Options{Concrete: concrete})
		m.items = map[string]*decl{"var.rest2_input": {}, "var.REST2_PLAIN_INPUT": {}}
		m.readEnvironment()
		want := 0
		if concrete {
			want = 1
		}
		if len(m.environment) != want || concrete && m.environment["rest2_input"] != "x=y" {
			t.Errorf("concrete=%t: inputs %v", concrete, m.environment)
		}
	}
	base := languageTree(t, map[string]string{"outside.tfvars": "disk", "root/plain": "file"})
	root := filepath.Join(base, "root")
	long := strings.Repeat("a", 1024)
	opt := Options{Root: root, Files: map[string][]byte{"../outside.tfvars": []byte("not an overlay"), "a:drive/main.tf": {}, "ok/main.tf": {}, "plain/sub/main.tf": {}, long + "/main.tf": {}}}
	if got, err := opt.inputBytes("../outside.tfvars"); err != nil || string(got) != "disk" {
		t.Errorf("outside var file = %q, %v", got, err)
	}
	m := rest2Module(t, opt)
	for dir, want := range map[string]bool{"a:drive": false, "plain/sub": false, "ok": true, long: false} {
		if got := m.hasVirtualDir(root, dir); got != want {
			t.Errorf("virtual %s = %t, want %t", dir, got, want)
		}
	}
}

func TestRest2RulesReadBoundary(t *testing.T) {
	root := languageTree(t, map[string]string{rulesFile: `rules { TFCK_UNTYPED = "off" }`, "child/.git": "gitdir: elsewhere", "child/sub/main.tf": ""})
	if levels, err := ReadRules(filepath.Join(root, "child", "sub")); err != nil || len(levels) != 0 {
		t.Errorf("rule lookup escaped repository: %v, %v", levels, err)
	}
	if err := os.Mkdir(filepath.Join(root, "child", rulesFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if levels, err := ReadRules(filepath.Join(root, "child")); err == nil || levels != nil {
		t.Errorf("unreadable nearest file = %v, %v", levels, err)
	}
	for _, value := range []string{"null", "local.level", "true", `false ? "off" : null`, `"off${null}"`, `"off-${local.level}"`} {
		if levels, err := parseRules([]byte("rules { TFCK_UNTYPED = " + value + " }")); err == nil || levels != nil || !strings.Contains(err.Error(), `.tfck.hcl:1: TFCK_UNTYPED must be`) {
			t.Errorf("invalid level %s: %v, %v", value, levels, err)
		}
	}
}

func TestRest2CompletionKinds(t *testing.T) {
	reg, err := provider.Load("testdata/language_schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	opt := snapshot(t, `data "ex_db" "test" {}`)
	opt.Provider = reg
	if got := Arguments(t.Context(), opt, "resource", []string{"data", "ex_db", "test"}, nil); len(got) != 0 {
		t.Errorf("data source offered as resource: %v", got)
	}
	opt.Root = filepath.Join(opt.Root, "does-not-exist")
	if got := Arguments(t.Context(), opt, "data", []string{"ex_db", "test"}, nil); !slices.ContainsFunc(got, func(f provider.Field) bool { return f.Name == "name" }) {
		t.Errorf("uncreated editor root lost completion: %v", got)
	}

	root := languageTree(t, map[string]string{
		"actual/main.tf":       `module "m" { source = "./child" }`,
		"actual/child/main.tf": "variable \"flag\" { type = bool }\noutput \"result\" { value = var.flag }\n",
		"schema.json":          `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/ex":{"ephemeral_resource_schemas":{"ex_lease":{"block":{}}}}}}`,
	})
	link := filepath.Join(root, "link")
	if err := os.Symlink("actual", link); err != nil {
		t.Fatal(err)
	}
	reg, err = provider.Load(filepath.Join(root, "schema.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	opt = Options{Root: link, Provider: reg}
	if got := Arguments(t.Context(), opt, "ephemeral", nil, nil); len(got) != 1 || got[0].Name != "ex_lease" {
		t.Errorf("ephemeral type completion: %v", got)
	}
	fields := Arguments(t.Context(), opt, "module", []string{"m"}, nil)
	if !slices.ContainsFunc(fields, func(f provider.Field) bool { return f.Name == "flag" && f.Required && f.Type == "bool" }) {
		t.Errorf("symlinked editor root lost child module inputs: %v", fields)
	}
	if len(fields) != 7 {
		t.Errorf("completion should offer six metadata fields and one input, not child outputs: %v", fields)
	}
}
