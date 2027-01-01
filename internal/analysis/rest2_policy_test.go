package analysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func TestRest2CoercionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		text             string
		actual, expected cty.Type
		strict, warn     bool
	}{
		{`("${1}")`, cty.Number, cty.String, true, false},
		{`("${true}")`, cty.Bool, cty.String, true, true},
		{`"1"`, cty.String, cty.Number, false, true},
		{`[1]`, cty.Tuple([]cty.Type{cty.Number}), cty.String, true, false},
		{`"1"`, cty.String, cty.List(cty.String), true, false},
		{`1.00`, cty.Number, cty.Number, true, false},
	} {
		m := rest2Module(t, Options{Strict: tc.strict})
		e := valuesExpr(t, tc.text)
		m.sources[e.Range().Filename] = []byte(tc.text)
		m.warnCoercion(e, e.Range(), tc.actual, tc.expected)
		got := rest2Diagnostics(m, "TFCK_COERCE")
		if tc.warn && (len(got) != 1 || got[0].Message != "Implicit primitive conversion" || got[0].Actual != tc.actual.FriendlyName() || got[0].Expected != tc.expected.FriendlyName()) || !tc.warn && len(got) != 0 {
			t.Errorf("%s: %s -> %s: %+v", tc.text, tc.actual.FriendlyName(), tc.expected.FriendlyName(), got)
		}
	}
	m := rest2Module(t, Options{Strict: true})
	null := valuesExpr(t, "null")
	m.checkResourceCoercion(cty.Object(map[string]cty.Type{"a": cty.Number}), "a", null, cty.NullVal(cty.String))
	if got := rest2Diagnostics(m, "TFCK_COERCE"); len(got) != 0 {
		t.Errorf("typed null should not suggest primitive conversion: %+v", got)
	}
	for _, tc := range []struct {
		source   string
		val      cty.Value
		expected cty.Type
		loaded   bool
	}{
		{"1.00", cty.NumberIntVal(1), cty.String, false},
		{"true", cty.True, cty.String, true},
		{"1.00", cty.NumberIntVal(1), cty.Number, true},
		{"null", cty.NullVal(cty.Number), cty.String, true},
	} {
		e := valuesExpr(t, tc.source).(*hclsyntax.LiteralValueExpr)
		e.Val = tc.val
		if tc.loaded {
			m.sources[e.Range().Filename] = []byte(tc.source)
		}
		if _, changed := m.changedNumber(e, tc.expected); changed {
			t.Errorf("%s with loaded=%t and expected %s classified as a changed number", tc.source, tc.loaded, tc.expected.FriendlyName())
		}
	}
	obj := cty.Object(map[string]cty.Type{"name": cty.String})
	for _, src := range []string{`{(var.key) = "ok"}`, `[( {name = "ok"} )]`} {
		typ := obj
		if strings.HasPrefix(src, "[") {
			typ = cty.List(obj)
		}
		m.checkLiteralExtras(valuesExpr(t, src), typ)
	}
	if got := rest2Diagnostics(m, "TFCK_EXTRA"); len(got) != 0 {
		t.Errorf("dynamic or valid object keys reported as extra: %+v", got)
	}
}

func TestRest2InputPostconditions(t *testing.T) {
	m := rest2Module(t, Options{})
	for _, tc := range []struct {
		condition         string
		value             cty.Value
		nonNull, nonEmpty bool
	}{
		{`null != var.x && ("" != var.x)`, cty.UnknownVal(cty.String).Mark("sensitive"), true, true},
		{`null != var.x && "" != var.x`, cty.DynamicVal, false, false},
		{`null != var.x && "" != var.x`, cty.StringVal("set"), false, false},
		{`"" != var.x`, cty.UnknownVal(cty.Number), false, false},
		{`"${""}${""}" != var.x`, cty.UnknownVal(cty.String), false, false},
	} {
		b := &hcl.Block{Labels: []string{"x"}, Body: rest2Body(t, "var.tf", "validation { condition = "+tc.condition+" }")}
		d := &decl{val: tc.value}
		m.acceptedInputs(b, d)
		plain, _ := d.val.Unmark()
		if d.nonNull != tc.nonNull || d.nonEmpty != tc.nonEmpty || d.val.IsMarked() != tc.value.IsMarked() || plain.Range().DefinitelyNotNull() != (tc.nonNull || tc.value.IsKnown()) {
			t.Errorf("%s with %v -> nonNull=%t nonEmpty=%t val=%v", tc.condition, tc.value, d.nonNull, d.nonEmpty, d.val)
		}
	}
}

func TestRest2ConventionEvidence(t *testing.T) {
	opt := snapshot(t, `locals { old = lookup({a = "b"}, "a") }
module "bitbucket" { source = "bitbucket.org/acme/repo" }
module "no_source" {}
module "null_source" { source = null }
module "wrong_source" { source = 2 }
module "nonconstant" { source = local.old }
module "unknown_template" { source = "bitbucket.org/${local.old}" }
module "bad_template" { source = "acme/example/test${null}" }
module "typed_null" { source = false ? "acme/example/test" : null }
module "pin" { source = "git::https://example.org/module.git?depth=1&ref=v1" }
resource "archive_file" "source" { source = "acme/example/test" }
resource "unknown_type" "t" {}
terraform {
  required_providers {
    archive = { source = "hashicorp/archive", version = "1.0.0" }
    unknown = { source = "not a valid address" }
  }
}
`)
	opt.Rules = map[string]string{"TFCK_LEGACY": "off", "TFCK_UNPINNED": "warning"}
	m := rest2Module(t, opt)
	if err := m.read(); err != nil {
		t.Fatal(err)
	}
	m.checkConventions()
	if got := rest2Diagnostics(m, "TFCK_UNPINNED"); len(got) != 1 || got[0].Range.Line != 2 || !strings.Contains(got[0].Message, "no ref") {
		t.Errorf("unexpected pin advice: %+v", got)
	}
	if got := rest2Diagnostics(m, "TFCK_LEGACY"); len(got) != 0 {
		t.Errorf("disabled convention still emitted diagnostics: %+v", got)
	}
	m.sources["main.tf"] = []byte(`locals {
  native = module.x.0
  index  = module.x[0]
  args   = lookup({}, ["a", "default"]...)
}`)
	m.sources["input.tfvars"] = []byte(`old = lookup({}, "a")`)
	m.checkLegacySyntax()
	if got := rest2Diagnostics(m, "TFCK_LEGACY"); len(got) != 1 || got[0].Suggestion != "[0]" || got[0].Range.File != "main.tf" || got[0].Range.Line != 2 {
		t.Errorf("unexpected legacy advice: %+v", got)
	}
}

func TestRest2MisspelledProviderEvidence(t *testing.T) {
	m := rest2Module(t, Options{Provider: rest2Registry(t)})
	m.providerConfigs = rest2Blocks(rest2Body(t, "main.tf", "provider \"ex\" {}\nprovider \"terraform\" {}"), "provider")
	for _, tc := range []struct {
		src, actual, want string
		missing           bool
	}{
		{`data "exx_db" "r" {}`, "exx_db", "ex_db", true},
		{`data "ex_dbx" "r" {}`, "ex_dbx", "ex_db", true},
		{`data "terrafom_remote_state" "r" {}`, "terrafom_remote_state", "terraform_remote_state", true},
		{`data "exx_db" "r" { provider = ex }`, "exx_db", "", false},
		{`resource "ex" "r" {}`, "ex", "", false},
	} {
		m.report.Diagnostics, m.seen = nil, map[string]bool{}
		b := rest2Body(t, "main.tf", tc.src).(*hclsyntax.Body).Blocks[0].AsHCLBlock()
		var actual bool
		if tc.missing {
			actual = m.missingType(b, m.resourceSchema(b, attributes(b.Body)))
		} else {
			actual = m.misspelledProvider(b)
		}
		got := rest2Diagnostics(m, "TFCK-V013")
		if actual != tc.missing || tc.missing && (len(got) != 1 || got[0].Actual != tc.actual || got[0].Suggestion != tc.want) || !tc.missing && len(got) != 0 {
			t.Errorf("%s: missing=%t, %+v", tc.src, actual, got)
		}
	}
}

func TestRest2VersionConflictLocation(t *testing.T) {
	m := rest2Module(t, Options{})
	m.address = "last.resource"
	for i, text := range []string{">= 2", ">= 3", "< 2", "< 1"} {
		req := versionRequirement{text: text, constraints: version.MustConstraints(version.NewConstraint(text)), at: hcl.Range{Filename: fmt.Sprintf("requirement-%d.tf", i)}}
		if m.providerVersions == nil {
			m.providerVersions = map[string][]versionRequirement{}
		}
		m.providerVersions[rest2Provider] = append(m.providerVersions[rest2Provider], req)
	}
	m.checkProviderVersions(nil)
	got := rest2Diagnostics(m, "TFCK_VERSION")
	if len(got) != 1 || got[0].Expected != ">= 2" || got[0].Actual != "< 2" || got[0].Address != "" || got[0].Range.File != "requirement-2.tf" || !slices.Equal(got[0].Related, []Location{{File: "requirement-0.tf", Line: 1, EndLine: 1, Column: 1, EndColumn: 1}}) || m.address != "last.resource" {
		t.Errorf("one version conflict should identify the first conflicting pair: %+v; address=%s", got, m.address)
	}
}
