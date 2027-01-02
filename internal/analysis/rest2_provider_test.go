package analysis

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

const rest2Provider = "registry.terraform.io/hashicorp/ex"

func rest2Registry(t *testing.T) *provider.Registry {
	t.Helper()
	r, err := provider.Load("testdata/language_schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRest2ProviderScopes(t *testing.T) {
	m := rest2Module(t, Options{Provider: rest2Registry(t)})
	const source = `check "malformed" {
  data "ex_db" {}
  assert { condition = true }
}
check "invariants" {
  data "ex_db" "first" {
    depends_on = 5
    lifecycle {}
  }
  data "ex_db" "second" { count = 1 }
  assert { condition = data.ex_db.first.name != null }
}
`
	m.sources["main.tf"] = []byte(source)
	m.checks = rest2Blocks(rest2Body(t, "main.tf", source), "check")
	previous := &decl{}
	m.current, m.address = previous, "caller.address"
	m.checkScopedBlocks()
	if m.current != previous || m.address != "caller.address" {
		t.Fatal("scoped data changed the caller context")
	}
	got := rest2Diagnostics(m, "TFCK_CHECK_DATA")
	if len(got) != 2 || got[0].Range.Line != 8 || got[1].Range.Line != 10 || len(got[1].Related) != 1 || got[1].Related[0].Line != 6 {
		t.Errorf("expected lifecycle and duplicate check data errors: %+v", got)
	}
	for _, fragment := range []string{"Invalid configuration", "depends_on requires a static list"} {
		if !slices.ContainsFunc(m.report.Diagnostics, func(d Diagnostic) bool {
			return d.Severity == "error" && strings.Contains(d.Message, fragment)
		}) {
			t.Errorf("missing %q: %+v", fragment, m.report.Diagnostics)
		}
	}
}

func TestRest2ProviderConfigDetails(t *testing.T) {
	opt := snapshot(t, `provider "ex" { retries = "03" }
provider "other" { setting = true }
`)
	opt.Provider = rest2Registry(t)
	opt.Files["nested.tf.json"] = []byte(`{"provider":{"ex":{"dynamic":{"auth":{}}}}}`)
	got := check(t, opt).Diagnostics
	for _, tc := range []struct{ code, address, message, expected, actual string }{
		{"TFCK_COERCE", "provider.ex", "Implicit primitive conversion", "number", "string"},
		{"TFCK_SCOPE", "provider.other", "Provider configuration schema unavailable for registry.terraform.io/hashicorp/other", "", ""},
		{"TFCK_DYNAMIC", "provider.ex", "Expected for_each and one content block", "", ""},
	} {
		if !slices.ContainsFunc(got, func(d Diagnostic) bool {
			return d.Code == tc.code && d.Address == tc.address && d.Message == tc.message && d.Expected == tc.expected && d.Actual == tc.actual
		}) {
			t.Errorf("missing %+v: %+v", tc, got)
		}
	}
	m := rest2Module(t, Options{Provider: opt.Provider})
	m.address = "prior"
	m.checkProviderConfig(rest2Blocks(rest2Body(t, "main.tf", `provider "ex" { retries = 3 }`), "provider")[0])
	if m.address != "prior" {
		t.Errorf("provider context leaked: %q", m.address)
	}
	m.requiredProviders = map[string]string{"ex": ""}
	m.report.Diagnostics = nil
	m.checkProviderConfig(rest2Blocks(rest2Body(t, "main.tf", `provider "ex" { retries = 3 }`), "provider")[0])
	if deferred := rest2Diagnostics(m, "TFCK_SCOPE"); len(deferred) != 1 || deferred[0].Message != "Provider configuration schema unavailable" {
		t.Errorf("unresolved provider address: %+v", deferred)
	}
}

func TestProviderConfigurationSourceLimits(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		missingFacts bool
		errors       int
		deferred     string
	}{
		{"missing facts", `region = "west"`, true, 0, "require live validation"},
		{"clean", `region = "west"`, false, 0, ""},
		{"unknown peer", "region = var.region\nretries = 3", false, 1, "retries"}, // It is not null.
		{"conflict", "region = \"west\"\nretries = 3", false, 1, "retries"},
		{"unread omitted", "auth { token = \"ok\" }", false, 0, ""},
		{"unread nested", "auth { token = \"ok\" }", false, 0, "auth.token"},
		{"nested", "auth { token = \"bad\" }", false, 1, ""},
		{"unknown nested", "auth { token = var.region }", false, 0, ""},
		{"dynamic", `dynamic "auth" {
  for_each = ["bad"]
  content { token = auth.value }
}`, false, 1, ""},
		{"unknown dynamic count", `dynamic "auth" {
  for_each = var.entries
  content { token = "bad" }
}`, false, 1, ""},
		{"empty dynamic", `dynamic "auth" {
  for_each = []
  content { token = "bad" }
}`, false, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rest2Registry(t)
			if !tc.missingFacts {
				unread := []string{"retries"}
				if tc.deferred == "auth.token" {
					unread = append(unread, tc.deferred)
				}
				r.WithSource(provider.SourceFacts{Types: map[string]source.Facts{provider.ConfigurationKey(rest2Provider): {
					Config: true,
					Limits: map[string][]source.Limit{
						"region":     {{Kind: "conflicts_with", Fields: []string{"retries"}}},
						"auth.token": {{Kind: "enum", Values: []string{"ok"}}},
					},
					Unread: unread,
				}}})
			}
			opt := snapshot(t, "variable \"region\" {\n type = string\n nullable = false\n}\nvariable \"entries\" { type = list(string) }\nprovider \"ex\" {\n"+tc.config+"\n}\n")
			opt.Provider = r
			got := check(t, opt)
			var errors int
			var deferred []string
			for _, d := range got.Diagnostics {
				if d.Code == "TFCK-V007" && d.Address == "provider.ex" && d.Severity == "error" {
					errors++
				}
				if d.Severity == "deferred" {
					deferred = append(deferred, d.Message)
				}
			}
			if got.Errors != tc.errors || errors != tc.errors || tc.deferred == "" && len(deferred) != 0 ||
				tc.deferred != "" && (len(deferred) != 1 || !strings.Contains(deferred[0], tc.deferred)) {
				t.Fatalf("errors %d, deferred %v: %+v", errors, deferred, got.Diagnostics)
			}
		})
	}
}

func TestRest2ProviderAliasDetails(t *testing.T) {
	for _, alias := range []string{`true ? null : "east"`, `"east${local.unknown}"`, `"east${null}"`} {
		scope := rest2Module(t, Options{Provider: rest2Registry(t)})
		b := &hcl.Block{Type: "provider", Labels: []string{"ex"}, Body: rest2Body(t, "main.tf", "alias = "+alias)}
		if got := configurationRef(b); got != "" {
			t.Errorf("invalid alias %s resolved to %q", alias, got)
		}
		scope.checkProviderConfig(b)
		if got := rest2Diagnostics(scope, "TFCK_PROVIDER"); len(got) != 1 || got[0].Message != "Invalid provider configuration alias" {
			t.Errorf("invalid alias %s: %+v", alias, got)
		}
	}
	m := rest2Module(t, Options{})
	m.prefix, m.address = "module.child.", "previous"
	m.providerRemaps = map[string]string{"ex.mapped": "ex.source"}
	m.items = map[string]*decl{}
	for _, b := range rest2Blocks(rest2Body(t, "main.tf", `resource "ex_db" "mapped" { provider = ex.mapped }
resource "ex_db" "missing" { provider = ex.missing }
`), "resource") {
		m.items[strings.Join(b.Labels, ".")] = &decl{block: b}
	}
	m.items["module.unloaded"] = &decl{block: rest2Blocks(rest2Body(t, "main.tf", `module "unloaded" { source = "./not-loaded" }`), "module")[0]}
	m.checkProviderAliases()
	got := rest2Diagnostics(m, "TFCK_PROVIDER")
	if len(got) != 1 || got[0].Address != "module.child.ex_db.missing" || got[0].Expected != "ex.mapped" || m.address != "previous" {
		t.Errorf("alias resolution or caller address: %+v, %q", got, m.address)
	}
}

func TestRest2ProviderFunctionDetails(t *testing.T) {
	m := rest2Module(t, Options{Provider: rest2Registry(t)})
	m.requiredProviders = map[string]string{"ex": rest2Provider, "core": rest2Provider, "unavailable": "registry.terraform.io/hashicorp/unavailable"}
	for _, tc := range []struct {
		call, summary, actual string
		handled               bool
	}{
		{`provider::ex::join("one")`, "Not enough function arguments", "1 arguments", true},
		{`provider::ex::join(["a", "b", "c"]...)`, "Too many function arguments", "", true},
		{`provider::ex::join("a", "b")`, "Call to unknown function", "", false},
		{`provider::unavailable::unknown()`, "Call to unknown function", "", false},
		{`core::unknown()`, "Call to unknown function", "", false},
		{`provider::ex()`, "Call to unknown function", "", false},
		{`provider::ex::unknown()`, "Call to unknown function", "", true},
	} {
		t.Run(tc.call, func(t *testing.T) {
			m.report.Diagnostics = nil
			e := valuesExpr(t, tc.call)
			r := e.Range()
			d := &hcl.Diagnostic{Severity: hcl.DiagError, Summary: tc.summary, Expression: e, Subject: &r}
			if got := m.providerFunctionDiagnostic(d); got != tc.handled {
				t.Fatalf("handled = %v, want %v", got, tc.handled)
			}
			got := rest2Diagnostics(m, "TFCK_FUNCTION")
			if tc.handled && (len(got) != 1 || got[0].Actual != tc.actual) || !tc.handled && len(got) != 0 {
				t.Errorf("function diagnostic: %+v", got)
			}
			d.Subject = nil
			if m.providerFunctionDiagnostic(d) {
				t.Error("handled a diagnostic without a source location")
			}
		})
	}
	for _, tc := range []struct {
		value            cty.Value
		expand, deferred bool
	}{
		{cty.UnknownVal(cty.String), false, false},
		{cty.UnknownVal(cty.List(cty.String)), false, false},
		{cty.UnknownVal(cty.String), true, false},
		{cty.TupleVal([]cty.Value{cty.StringVal("a"), cty.StringVal("b")}), true, false},
		{cty.UnknownVal(cty.List(cty.String)), true, true},
		{cty.DynamicVal, true, true},
	} {
		m.report.Diagnostics = nil
		m.seen = map[string]bool{}
		src := `provider::ex::join(arg)`
		if tc.expand {
			src = `provider::ex::join(arg...)`
		}
		e := valuesExpr(t, src)
		ctx := &hcl.EvalContext{Variables: bindings{"arg": tc.value}}
		m.providerFunctions(e, ctx)
		if _, ok := ctx.Functions["provider::ex::join"]; !ok || (len(rest2Diagnostics(m, "TFCK_SCOPE")) > 0) != tc.deferred {
			t.Errorf("%s with %v: %+v", src, tc.value, m.report.Diagnostics)
		}
	}
}

func TestRest2ProviderWithNoFunctions(t *testing.T) {
	root := languageTree(t, map[string]string{"schema.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/ex":{"provider":{"block":{}}}}}`})
	reg, err := provider.Load(filepath.Join(root, "schema.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	m := rest2Module(t, Options{Provider: reg})
	m.requiredProviders = map[string]string{"ex": rest2Provider}
	e := valuesExpr(t, `provider::ex::unknown()`)
	_, ds := e.Value(m.context(e, nil))
	if len(ds) != 1 || !m.providerFunctionDiagnostic(ds[0]) {
		t.Fatalf("expected missing function error, got %s", ds)
	}
	if got := rest2Diagnostics(m, "TFCK_FUNCTION"); len(got) != 1 || got[0].Expected != "a function declared by the provider" {
		t.Errorf("missing function guidance: %+v", got)
	}
}

func TestRest2FunctionSyntax(t *testing.T) {
	m := rest2Module(t, Options{Provider: rest2Registry(t)})
	m.requiredProviders = map[string]string{"ex": rest2Provider, "unavailable": "registry.terraform.io/hashicorp/unavailable"}
	for _, bad := range []string{"provider::ex", "provider::unavailable::a::b", "other::ex::join"} {
		e := &hclsyntax.FunctionCallExpr{Name: bad}
		ctx := &hcl.EvalContext{Functions: map[string]function.Function{}}
		m.providerFunctions(e, ctx)
		if len(ctx.Functions) != 0 || len(m.report.Diagnostics) != 0 {
			t.Errorf("unrecognized namespace %q installed a function or emitted a provider diagnostic: %v %+v", bad, ctx.Functions, m.report.Diagnostics)
		}
	}
	const src = `[provider::ex::join("x", "y"), length([]), max(1, 2)]`
	if got := m.syntaxOf(valuesExpr(t, src)); !got.providerCalls {
		t.Error("ordinary calls after a provider call hid its namespace")
	}
	const jsonSource = `{"a":{"${provider::ex::join(\"a\",\"b\")}":["${provider::ex::many(\"x\")}"]}}`
	f, ds := hclparse.NewParser().ParseJSON([]byte(jsonSource), "main.tf.json")
	if ds.HasErrors() {
		t.Fatal(ds)
	}
	expr := attributes(f.Body)["a"].Expr
	ctx := &hcl.EvalContext{}
	m.providerFunctions(expr, ctx)
	for _, name := range []string{"provider::ex::join", "provider::ex::many"} {
		if _, ok := ctx.Functions[name]; !ok {
			t.Errorf("nested JSON missed %s: %v", name, ctx.Functions)
		}
	}
}
