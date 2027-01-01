package analysis

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func TestProvisionerAlternativesAgreeWithConcreteValues(t *testing.T) {
	marked := cty.UnknownVal(cty.String).RefineNotNull().Mark("sensitive")
	states := []struct {
		value cty.Value
		set   []int
	}{
		{cty.NilVal, []int{0}}, {cty.NullVal(cty.String), []int{0}},
		{cty.StringVal("known"), []int{1}}, {marked, []int{1}},
		{cty.UnknownVal(cty.String), []int{0, 1}},
	}
	for _, a := range states {
		for _, b := range states {
			valid, invalid := false, false
			for _, x := range a.set {
				for _, y := range b.set {
					valid, invalid = valid || x+y == 1, invalid || x+y != 1
				}
			}
			s := &session{ctx: t.Context(), seen: map[string]bool{}}
			(&module{session: s}).checkProvisionerAlternatives(bindings{"source": a.value, "content": b.value}, hcl.Range{}, "source", "content")
			want := ""
			switch {
			case !valid:
				want = "TFCK_PROVISIONER:error"
			case invalid:
				want = "TFCK_SCOPE:deferred"
			}
			var got []string
			for _, d := range s.report.Diagnostics {
				got = append(got, d.Code+":"+d.Severity)
			}
			if strings.Join(got, ";") != want {
				t.Fatalf("source=%v, content=%v: got %v, want %q", a.value, b.value, got, want)
			}
		}
	}
}

func TestLifecyclePathsWithKnownShape(t *testing.T) {
	shape := cty.Object(map[string]cty.Type{
		"rows": cty.List(cty.Object(map[string]cty.Type{"name": cty.String})),
		"tags": cty.Map(cty.String),
		"raw":  cty.DynamicPseudoType,
	})
	for _, tc := range []struct{ expr, severity string }{
		{`[rows[0].name]`, ""}, {`[rows["key"].name]`, "warning"},
		{`[tags["key"]]`, ""}, {`[rows[0].nope]`, "error"},
		{`["rows[0].name"]`, ""}, {`["${var.path}"]`, "error"},
		{`[1 + 1]`, "error"},
	} {
		s := &session{seen: map[string]bool{}, ctx: t.Context()}
		(&module{session: s}).ignoreChanges(block2Expr(t, tc.expr), shape)
		var got []string
		for _, d := range s.report.Diagnostics {
			got = append(got, d.Severity)
		}
		if strings.Join(got, ";") != tc.severity {
			t.Errorf("%s: got %v want %q", tc.expr, got, tc.severity)
		}
	}
	for _, path := range []string{"rows[2].name", "raw.unknown.tail"} {
		tr, ds := hclsyntax.ParseTraversalAbs([]byte("object."+path), "main.tf", hcl.InitialPos)
		if ds.HasErrors() || !validTriggerPath(shape, tr[1:]) {
			t.Errorf("a valid trigger path was rejected: %s (%v)", path, ds)
		}
	}
}

func TestStaticReferencesInUnexpandedBody(t *testing.T) {
	const src = `count = var.checked_elsewhere
input = try(var.no_input, null)
dynamic "child" {
  for_each = try(var.no_collection, [])
  iterator = item
  labels = [can(var.no_label) ? "yes" : "no"]
  content { source = try(var.no_nested_source, item.value) }
}
lifecycle {
  ignore_changes = [relative.attribute]
  replace_triggered_by = [checked.elsewhere]
  precondition {
    condition = can(var.no_condition)
    error_message = "condition did not hold"
  }
}
`
	f, ds := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	s := &session{Options: Options{syntaxMemo: new(syntaxMemo)}, sources: map[string][]byte{"main.tf": []byte(src)}, seen: map[string]bool{}, ctx: t.Context()}
	m := &module{session: s, base: &hcl.EvalContext{}}
	m.checkStaticReferences(attributes(f.Body), nil)
	m.checkNestedReferences(f.Body, nil)
	want := []string{"no_input", "no_collection", "no_label", "no_nested_source", "no_condition"}
	var got []string
	for _, d := range s.report.Diagnostics {
		name, ok := strings.CutPrefix(d.Message, "Undeclared reference var.")
		name, recovered := strings.CutSuffix(name, ". try and can cannot catch an undeclared name.")
		if d.Code != "TFCK_REFERENCE" || !ok || !recovered {
			t.Errorf("unexpected finding: %+v", d)
		}
		got = append(got, name)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpanded body hid a reference or checked something out of scope: %v", got)
	}
}

func TestDeclarationNameSourceRange(t *testing.T) {
	m := &module{session: &session{sources: map[string][]byte{"main.tf.json": []byte(`"éphemeral"`)}}}
	for _, tc := range []struct {
		start, end int
		want       string
	}{
		{0, len(`"éphemeral"`), "éphemeral"}, {0, 1, ""}, {-1, 5, ""}, {3, 2, ""}, {0, 99, ""},
	} {
		r := hcl.Range{Filename: "main.tf.json", Start: hcl.Pos{Byte: tc.start}, End: hcl.Pos{Byte: tc.end}}
		if got := m.nameAt(r); got != tc.want {
			t.Errorf("bytes [%d:%d]: got %q want %q", tc.start, tc.end, got, tc.want)
		}
	}
}

func TestLanguageTypoUsesOnlyEditableName(t *testing.T) {
	for _, file := range []string{"main.tf", "main.tf.json"} {
		src := "variable \"example\" {\n  type = string\n  ephemral = true\n}\n"
		if strings.HasSuffix(file, ".json") {
			src = `{"variable":{"example":{"type":"string","ephemral":true,"private/value":true}}}`
		}
		r := check(t, Options{Root: t.TempDir(), Files: map[string][]byte{file: []byte(src)}})
		var suggestion, generic int
		for _, d := range r.Diagnostics {
			if strings.Contains(fmt.Sprintf("%+v", d), "private/value") {
				t.Fatal("invalid JSON property leaked into the report")
			}
			if d.Code == "TFCK_ARGUMENT" && d.Suggestion == "ephemeral" && d.Range.File == file {
				suggestion++
			} else if d.Code == "TFCK_ARGUMENT" && d.Suggestion == "" {
				generic++
			}
		}
		if suggestion != 1 || (generic == 1) != strings.HasSuffix(file, ".json") {
			t.Fatalf("wrong findings for %s: %+v", file, r.Diagnostics)
		}
	}
}

func TestProviderRequirementsUseInitKnownValues(t *testing.T) {
	opt := snapshot(t, `locals {
  good = local.indirect
  indirect = "example/source"
  cycle = local.cycle
}
variable "ordinary" { type = string }
variable "special" {
  type = string
  const = true
  default = "example/default"
}
terraform {
  required_providers {
    explicit = { source = local.good, version = "~> 2.1", configuration_aliases = [explicit.other] }
    legacy = ">= 1.0"
    implied = { version = "~> 1.5" }
    cyclic = { source = local.cycle }
    ordinary = { source = var.ordinary }
    special = { source = var.special }
    bad = { source = [] }
  }
}
`)
	s := &session{Options: opt.withShared(), rootDir: opt.Root, ctx: t.Context(), sources: map[string][]byte{}, seen: map[string]bool{}}
	m := s.newModule(nil, ".", "", nil)
	if err := m.read(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"explicit": "registry.terraform.io/example/source", "legacy": "registry.terraform.io/hashicorp/legacy", "implied": "registry.terraform.io/hashicorp/implied",
		"cyclic": "", "ordinary": "", "special": "", "bad": "",
	} {
		if got := m.localProviderAddress(name); got != want {
			t.Errorf("provider %s: got %q, want %q", name, got, want)
		}
	}
	if !slices.Equal(m.expectedAliases, []string{"explicit.other"}) || len(m.providerVersions) != 3 {
		t.Fatalf("lost an alias or version constraint: %v / %v", m.expectedAliases, m.providerVersions)
	}
}

func TestOverrideReplacesDynamicBlockType(t *testing.T) {
	parse := func(src string) *hclsyntax.Body {
		t.Helper()
		f, ds := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		return f.Body.(*hclsyntax.Body)
	}
	plain := "step { n = 1 }\n"
	dynamic := "dynamic \"step\" {\n for_each = [1]\n content { n = step.value }\n}\n"
	for _, tc := range []struct{ base, override, want string }{
		{plain, dynamic, "dynamic"}, {dynamic, plain, "step"},
	} {
		base, override := parse(tc.base+"other {}\n"), parse(tc.override)
		merged := mergeNative(base, override, false, false)
		if len(merged.Blocks) != 2 || merged.Blocks[0].Type != "other" || merged.Blocks[1].Type != tc.want || len(base.Blocks) != 2 || len(override.Blocks) != 1 {
			t.Fatalf("override should replace the entire step group without mutating the inputs: %+v", merged.Blocks)
		}
	}
	for _, s := range []string{"override.tf", "override.tf.json", "modules/next_override.tf.json"} {
		if !IsOverrideFile(s) {
			t.Errorf("not recognized as an override: %s", s)
		}
	}
	for _, s := range []string{"override.tf.json.json", "override.tftest.hcl", "fooverride.tf", "ordinary.tf"} {
		if IsOverrideFile(s) {
			t.Errorf("not an override: %s", s)
		}
	}
}

func TestBackendStateIdentityRequiresKnownSettings(t *testing.T) {
	get := func(kind string, vars bindings) string {
		return stateIdentity(kind, func(name string) cty.Value { return vars[name] })
	}
	base := get("s3", bindings{"key": cty.StringVal("path/state"), "bucket": cty.StringVal("sample")})
	if base == "" || base == get("s3", bindings{"key": cty.StringVal("path/state"), "bucket": cty.StringVal("another")}) ||
		base == get("s3", bindings{"key": cty.StringVal("path/state"), "bucket": cty.StringVal("sample"), "workspace_key_prefix": cty.StringVal("another")}) {
		t.Fatal("different state objects should have distinct identities")
	}
	for _, v := range []cty.Value{cty.NilVal, cty.NullVal(cty.String), cty.UnknownVal(cty.String), cty.True, cty.StringVal("path/state").Mark("sensitive")} {
		if got := get("s3", bindings{"key": v, "bucket": cty.StringVal("sample")}); got != "" {
			t.Errorf("cannot compare state with an unavailable key of type %s", v.Type().FriendlyName())
		}
	}
	root := t.TempDir()
	if _, err := CheckRepository(t.Context(), root, []string{"missing"}, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing root: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := CheckRepository(ctx, root, []string{"."}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled repository scan: %v", err)
	}
}

func TestRepositoryUsesFirstKnownStateOwner(t *testing.T) {
	const backend = "terraform {\n  backend \"http\" { address = \"https://example.test/state\" }\n}\n"
	root := languageTree(t, map[string]string{
		"a/main.tf": backend + `output "actual" { value = 1 }`,
		"b/main.tf": backend,
		"c/main.tf": backend,
		"read/main.tf": `data "terraform_remote_state" "known" {
  backend = "http"
  config = { address = "https://example.test/state" }
}
data "terraform_remote_state" "null_config" {
  backend = "http"
  config = true ? null : { address = "https://example.test/state" }
}
data "terraform_remote_state" "wrong_type" {
  backend = true
  config = { address = "https://example.test/state" }
}
locals {
  good = data.terraform_remote_state.known.outputs.actual
  bad = data.terraform_remote_state.known.outputs.actua
  unknown = data.terraform_remote_state.null_config.outputs.actua
  type = data.terraform_remote_state.wrong_type.outputs.actua
}
`,
	})
	r, err := CheckRepository(t.Context(), root, []string{"a", "b", "c", "read"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Errors != 1 || len(r.Diagnostics) != 3 {
		t.Fatalf("wrong cross-root findings: %+v", r.Diagnostics)
	}
	for _, d := range r.Diagnostics {
		if d.Code != "TFCK_BACKEND" {
			t.Fatalf("unrelated finding: %+v", d)
		}
		if d.Severity == "warning" && (len(d.Related) != 1 || d.Related[0].File != "a/main.tf") {
			t.Errorf("warning did not point to the first owner: %+v", d)
		}
		if d.Severity == "error" && (d.Range.File != "read/main.tf" || d.Range.Line != 15 || d.Suggestion != "actual") {
			t.Errorf("wrong producer output finding: %+v", d)
		}
	}
}

func TestLockPlatformWarningNeedsOnePlatformHash(t *testing.T) {
	for _, tc := range []struct {
		hashes string
		warn   bool
	}{
		{`["h1:one"]`, true}, {`["zh:universal"]`, false},
		{`["h1:one", "h1:two"]`, false}, {`["h1:one", "zh:universal"]`, false},
		{`[]`, false}, {`[null]`, false}, {`[1]`, false}, {`null`, false}, {`"h1:one"`, false}, {`var.hashes`, false},
	} {
		s := &session{Options: Options{Cache: new(SyntaxCache)}, sources: map[string][]byte{}, seen: map[string]bool{}}
		src := fmt.Appendf(nil, "provider \"registry.terraform.io/example/sample\" {\n hashes = %s\n}", tc.hashes)
		(&module{session: s}).checkLockPlatforms(src)
		if ds := s.report.Diagnostics; (len(ds) == 1) != tc.warn || len(ds) > 1 {
			t.Errorf("%s: unexpected lock findings: %+v", tc.hashes, ds)
		}
	}
}

func TestUnusedChildFindingAtDeclaration(t *testing.T) {
	root := languageTree(t, map[string]string{
		"main.tf":       "variable \"n\" { type = number }\nmodule \"child\" {\n source = \"./child\"\n count = var.n\n}\n",
		"child/main.tf": "# a comment\noutput \"unused\" { value = 1 }",
	})
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	r := check(t, Options{Root: root, Unused: map[string]map[string]string{
		filepath.Join(real, "child"): {"output.unused": "No caller reads this output", "output.missing": "Not a current declaration"},
	}})
	var got []string
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_UNUSED" {
			got = append(got, fmt.Sprintf("%s:%d %s %s", d.Range.File, d.Range.Line, d.Certainty, d.Address))
		}
	}
	if !slices.Equal(got, []string{"child/main.tf:2 definite "}) {
		t.Fatalf("wrong declaration finding for unused child output: %q", got)
	}
}
