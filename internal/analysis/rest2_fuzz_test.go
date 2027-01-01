package analysis

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

func FuzzRest2Rules(f *testing.F) {
	for _, seed := range []string{"", `rules { TFCK_UNTYPED = "warn" }`, `rules { TFCK_EXPRESSION = null }`, "rules {\n  nested {}\n}", "rules { TFCK_EVAL = \"off\" }"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 1024 {
			return
		}
		got, err := parseRules([]byte(src))
		if err != nil {
			if got != nil || !strings.HasPrefix(err.Error(), rulesFile+":") {
				t.Fatalf("bad rule error: %v, %v", got, err)
			}
			return
		}
		var normalized strings.Builder
		normalized.WriteString("rules {\n")
		for _, k := range slices.Sorted(maps.Keys(got)) {
			v, ok := map[string]string{"off": "off", "warning": "warn", "error": "error"}[got[k]]
			if !ok || !knownIgnoreCode(k) || k == "TFCK_EVAL" {
				t.Fatalf("invalid successful result: %v", got)
			}
			fmt.Fprintf(&normalized, "%s = %q\n", k, v)
		}
		normalized.WriteString("}\n")
		if again, err := parseRules([]byte(normalized.String())); err != nil || !maps.Equal(got, again) {
			t.Fatalf("round trip %v -> %v: %v", got, again, err)
		}
	})
}

func FuzzRest2ModuleAddress(f *testing.F) {
	for _, seed := range []string{"github.com/acme/repo.git//sub?ref=v1", "github.com/acme/repo/extra", "acme/example/test", "git::ssh://git@example.org/acme/repo", "../relative", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 512 {
			return
		}
		got := installedSource(src)
		if again := installedSource(got); got != again {
			t.Fatalf("manifest spelling did not stabilize: %q -> %q -> %q", src, got, again)
		}
	})
}

func FuzzRest2Traversal(f *testing.F) {
	for _, seed := range []string{"var.foo", "(é.nested.foo)", "var.a[0]", "1", "path.module", "each.value.key", "a[]"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 512 {
			return
		}
		e, ds := hclsyntax.ParseExpression([]byte(src), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			return
		}
		got := attrPath(e)
		tr, ds := hcl.AbsTraversalForExpr(e)
		if ds.HasErrors() {
			if got != "" {
				t.Fatalf("non-traversal became %q", got)
			}
			return
		}
		want := tr.RootName()
		for _, step := range tr[1:] {
			if a, ok := step.(hcl.TraverseAttr); ok {
				want += "." + a.Name
			} else {
				want = ""
				break
			}
		}
		if got != want {
			t.Fatalf("path = %q, want %q", got, want)
		}
	})
}

func FuzzRest2Alias(f *testing.F) {
	for _, seed := range []string{`"west"`, `"☀"`, `"東京"`, `"bad.dot"`, `""`, `"${local.x}"`, `null`, `true`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 512 {
			return
		}
		file, ds := hclsyntax.ParseConfig([]byte("alias = "+src), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			return
		}
		got := configurationRef(&hcl.Block{Labels: []string{"ex"}, Body: file.Body})
		v, ds := attributes(file.Body)["alias"].Expr.Value(nil)
		if !ds.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type() == cty.String {
			want := ""
			if hclsyntax.ValidIdentifier(v.AsString()) {
				want = "ex." + v.AsString()
			}
			if got != want {
				t.Fatalf("alias = %q, want %q", got, want)
			}
		} else if got != "" && got != "ex.true" && got != "ex.false" {
			t.Fatalf("invalid alias resolved to %q", got)
		}
	})
}

func FuzzRest2EnvironmentValue(f *testing.F) {
	for _, seed := range []string{"1", "null", "[true, false]", "var.other", "foo=bar", "", "{key=2}"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 512 {
			return
		}
		m := rest2Module(t, Options{})
		at := hcl.Range{Filename: "main.tf", Start: hcl.InitialPos, End: hcl.InitialPos}
		if got := m.environmentValue("TF_VAR_input", src, true, cty.String, at); !got.RawEquals(cty.StringVal(src)) || len(m.report.Diagnostics) != 0 {
			t.Fatalf("literal input changed: %v", got)
		}
		got := m.environmentValue("TF_VAR_input", src, false, cty.DynamicPseudoType, at)
		want := cty.DynamicVal
		e, ds := hclsyntax.ParseExpression([]byte(src), at.Filename, at.Start)
		if !ds.HasErrors() {
			want, ds = e.Value(nil)
		}
		if ds.HasErrors() {
			if m.report.Errors != 1 || !got.RawEquals(cty.DynamicVal) || m.report.Diagnostics[0].Message != "Invalid HCL expression in TF_VAR_input" {
				t.Fatalf("invalid input: %+v, %v", m.report.Diagnostics, got)
			}
		} else if !got.RawEquals(want) || len(m.report.Diagnostics) != 0 {
			t.Fatalf("evaluated environment input = %v, want %v", got, want)
		}
	})
}

func FuzzRest2NumberSpelling(f *testing.F) {
	for _, seed := range []string{"1", "1.00", "1e5", "(0.0)", "true", "null", "\"1.00\"", "-7"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 64 || strings.ContainsAny(src, "eE") && len(src) > 5 {
			return
		}
		const name = "main.tf"
		e, ds := hclsyntax.ParseExpression([]byte(src), name, hcl.InitialPos)
		if ds.HasErrors() {
			return
		}
		m := rest2Module(t, Options{})
		m.sources[name] = []byte(src)
		text, changed := m.changedNumber(e, cty.String)
		if minus, ok := unparen(e).(*hclsyntax.UnaryOpExpr); ok && minus.Op == hclsyntax.OpNegate {
			return // TestNumbersThatLoseDigits covers the sign.
		}
		x, ok := unparen(e).(*hclsyntax.LiteralValueExpr)
		if !ok || x.Val.Type() != cty.Number || x.Val.IsNull() {
			if changed || text != "" {
				t.Fatalf("not a numeric literal: %q %t", text, changed)
			}
			return
		}
		want, err := convert.Convert(x.Val, cty.String)
		slice := string(x.Range().SliceBytes([]byte(src)))
		if err != nil || text != slice || changed != (slice != want.AsString()) {
			t.Fatalf("literal %q -> %q (changed=%t), cty string %v, error %v", slice, text, changed, want, err)
		}
	})
}

func FuzzRest2ProviderCallJSON(f *testing.F) {
	for _, seed := range []string{"literal", "${", "${provider::ex::join(1, 2)}", "${length([])}", "$${provider::ex::join(1, 2)}"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, template string) {
		if len(template) > 384 {
			return
		}
		if !strings.Contains(template, "provider::") {
			return
		}
		const filename = "main.tf.json"
		data, err := json.Marshal(map[string]any{"value": []any{map[string]string{"x": template}, template}})
		if err != nil {
			t.Fatal(err)
		}
		file, ds := hclparse.NewParser().ParseJSON(data, filename)
		if ds.HasErrors() {
			return // HCL reads less than encoding/json writes.
		}
		e := attributes(file.Body)["value"].Expr
		var got, want []string
		visitProviderCalls(e, func(call *hclsyntax.FunctionCallExpr) {
			if strings.HasPrefix(call.Name, "provider::") {
				got = append(got, call.Name)
			}
		})
		if tree, ds := hclsyntax.ParseTemplate([]byte(strings.ToValidUTF8(template, "\uFFFD")), filename, hcl.InitialPos); !ds.HasErrors() {
			_ = hclsyntax.VisitAll(tree, func(n hclsyntax.Node) hcl.Diagnostics {
				if x, ok := n.(*hclsyntax.FunctionCallExpr); ok && strings.HasPrefix(x.Name, "provider::") {
					want = append(want, x.Name)
				}
				return nil
			})
			want = append(want, slices.Clone(want)...)
			if !slices.Equal(got, want) {
				t.Fatalf("JSON provider calls %v, template calls %v", got, want)
			}
		}
	})
}

func FuzzRest2Escape(f *testing.F) {
	for _, seed := range []string{"", "input = 3", "nested {}", "_ {}", "count = 2", "lifecycle {}", "_ { count = 7 }"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 512 {
			return
		}
		file, ds := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			return
		}
		m := rest2Module(t, Options{})
		body := file.Body.(*hclsyntax.Body)
		wrapped := m.wrapConfig(body, resourceMeta)
		if m.report.Errors != 0 {
			return
		}
		oneMeta, one := m.configBody(body, resourceMeta)
		twoMeta, two := m.configBody(wrapped, resourceMeta)
		if !maps.Equal(one.(*hclsyntax.Body).Attributes, two.(*hclsyntax.Body).Attributes) ||
			!slices.Equal(one.(*hclsyntax.Body).Blocks, two.(*hclsyntax.Body).Blocks) ||
			!slices.Equal(slices.Sorted(maps.Keys(oneMeta.Attributes)), slices.Sorted(maps.Keys(twoMeta.Attributes))) || m.report.Errors != 0 {
			t.Fatal("wrapping changed the configuration or metadata")
		}
	})
}

func FuzzRest2VersionConstraint(f *testing.F) {
	f.Add(uint8(4), uint8(8), ">= 0.0.4, != 0.0.5")
	f.Add(uint8(4), uint8(4), "!= 0.0.4")
	f.Add(uint8(0), uint8(1), "~> 0.0.0")
	f.Fuzz(func(t *testing.T, start, width uint8, extra string) {
		if len(extra) > 256 {
			return
		}
		lo := int(start % 20)
		hi := lo + int(width%12)
		text := ">= 0.0." + strconv.Itoa(lo) + ", <= 0.0." + strconv.Itoa(hi) + ", " + extra
		constraints, err := version.NewConstraint(text)
		if err != nil {
			return
		}
		for _, c := range constraints {
			v, err := version.NewVersion(strings.TrimLeft(c.String(), "=!<>~ "))
			if err != nil || v.Prerelease() != "" || len(v.Segments()) > 3 {
				return
			}
			for _, n := range v.Segments() {
				if n > 1000 {
					return
				}
			}
		}
		want := false
		for n := lo; n <= hi; n++ {
			v := version.Must(version.NewVersion("0.0." + strconv.Itoa(n)))
			want = want || constraints.Check(v)
		}
		if got := satisfiable([]versionRequirement{{constraints: constraints}}); got != want {
			t.Fatalf("satisfiable(%q) = %t, want %t", text, got, want)
		}
	})
}
