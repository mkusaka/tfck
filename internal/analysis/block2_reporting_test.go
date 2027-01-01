package analysis

import (
	"slices"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func TestReportSuppressionBoundary(t *testing.T) {
	for _, tc := range []struct {
		code, severity string
		syntax, want   bool
	}{
		{"TFCK_REFERENCE", "error", false, true},
		{"TFCK_UNTYPED", "warning", false, true},
		{"TFCK_EXPRESSION", "error", true, false},
		{"TFCK_SCOPE", "deferred", false, false},
		{"TFCK_EVAL", "error", false, false},
	} {
		d := Diagnostic{Code: tc.code, Severity: tc.severity, syntaxError: tc.syntax}
		if d.Suppressible() != tc.want {
			t.Errorf("wrong suppression policy for %+v", d)
		}
	}
	opt := snapshot(t, "locals {} # tfck:ignore\nlocals { a = var.missing } # tfck:ignore TFCK_TRY\nlocals { b = var.missing } # tfck:ignore TFCK_REFERENCE\n")
	r := check(t, opt)
	if len(r.Suppressed) != 1 || r.Errors != 1 || len(r.Diagnostics) < 2 {
		t.Fatalf("wrong suppressions or counts: %+v", r)
	}
	if r.Diagnostics[0].Code != "TFCK_IGNORE" || r.Diagnostics[1].Code != "TFCK_REFERENCE" || r.InSource[0].Range.Line != 3 {
		t.Fatalf("wrong diagnostic order or suppressed finding: %+v", r)
	}
}

func TestIgnoreCoverageAcrossFiles(t *testing.T) {
	const a, b = "main.tf", "other.tf"
	for _, level := range []string{"error", "warning"} {
		s := &session{sources: map[string][]byte{}, seen: map[string]bool{}}
		for _, name := range []string{a, b} {
			s.readIgnores(name, []byte("locals {} # tfck:ignore TFCK_REFERENCE"))
		}
		s.add("TFCK_COUNT", level, "an expansion problem", hcl.Range{Filename: a, Start: hcl.InitialPos})
		s.applyIgnores()
		var files []string
		for _, d := range s.report.Diagnostics {
			if d.Code == "TFCK_IGNORE" {
				files = append(files, d.Range.File)
			}
		}
		slices.Sort(files)
		want := []string{a, b}
		if level == "error" {
			want = []string{b}
		}
		if !slices.Equal(files, want) {
			t.Errorf("%s: got %v, want %v", level, files, want)
		}
	}
	if r := check(t, snapshot(t, `locals { /* tfck:ignore TFCK_REFERENCE */ a = var.missing }`)); r.Errors != 1 || len(r.Suppressed) != 0 {
		t.Fatalf("a comment before more code must not waive a finding: %+v", r)
	}
	const comment = "locals {} # tfck:ignore TFCK_REFERENCE\r\n"
	s := &session{sources: map[string][]byte{}, seen: map[string]bool{}}
	s.readIgnores("config.tf.json", []byte(comment))
	if len(s.ignores) != 0 {
		t.Fatal("applied native comment syntax to JSON")
	}
	s.readIgnores(a, []byte(comment))
	x := s.ignores[a][0]
	if x.at.End.Line != 1 || x.at.End.Byte != len(comment)-2 {
		t.Fatalf("directive range includes CRLF: %v", x.at)
	}
	s.sources[a] = []byte(comment)
	s.readIgnores(a, []byte(comment))
	if len(s.ignores[a]) != 1 {
		t.Fatal("re-reading the same input lost its directive")
	}
	s.readIgnores(a, []byte("locals {}"))
	if len(s.ignores[a]) != 0 {
		t.Fatal("a directive was transferred to different contents")
	}
}

func TestIgnoreIncompleteExpansion(t *testing.T) {
	const src = `resource "terraform_data" "empty" {
  count = 0
  input = 3 # tfck:ignore TFCK_REFERENCE
}
locals { ok = true } # tfck:ignore TFCK_REFERENCE
`
	opt := snapshot(t, src)
	opt.Files["json.tf.json"] = []byte(`{"resource":{"terraform_data":{"empty_json":{"count":0}}}}`)
	if got := found(t, opt, "TFCK_IGNORE"); got != "TFCK_IGNORE 5" {
		t.Fatalf("want only the fully checked directive flagged, got %q", got)
	}
}

func TestIgnoreProviderAvailability(t *testing.T) {
	for _, tc := range []struct {
		code             string
		coverage         providerCoverage
		deferred         string
		concrete, viable bool
	}{
		{"TFCK_EPHEMERAL", providerCoverage{schema: true}, "", false, true},
		{"TFCK_EPHEMERAL", providerCoverage{}, "", false, false},
		{"TFCK_RANGE", providerCoverage{catalog: true}, "TFCK-V011", false, false},
		{"TFCK_RANGE", providerCoverage{schema: true}, "", false, false},
		{"TFCK_RANGE", providerCoverage{rpc: true}, "", false, true},
		{"TFCK_RANGE", providerCoverage{catalog: true}, "", true, false},
		{"TFCK-V005", providerCoverage{schema: true}, "TFCK-V008", false, false},
		{"TFCK-V005", providerCoverage{schema: true}, "", false, true},
		{"TFCK-V005", providerCoverage{catalog: true}, "", false, false},
		{"TFCK-V007", providerCoverage{catalog: true}, "TFCK-V011", false, false},
		{"TFCK-V007", providerCoverage{catalog: true}, "TFCK-V008", false, false},
		{"TFCK-V008", providerCoverage{catalog: true}, "", false, true},
		{"TFCK-V008", providerCoverage{schema: true}, "", false, true},
		{"TFCK-V008", providerCoverage{schema: true}, "TFCK-V011", false, false},
		{"TFCK-V008", providerCoverage{}, "", false, false},
		{"TFCK_REFERENCE", providerCoverage{}, "TFCK_REFERENCE", false, false},
	} {
		s := &session{Options: Options{Concrete: tc.concrete}, ignoreProvider: &tc.coverage, sources: map[string][]byte{}, seen: map[string]bool{}}
		s.readIgnores("main.tf", []byte("locals {} # tfck:ignore "+tc.code))
		if tc.deferred != "" {
			s.add(tc.deferred, "deferred", "not checked", hcl.Range{Filename: "other.tf"})
		}
		s.applyIgnores()
		if got := slices.ContainsFunc(s.report.Diagnostics, func(d Diagnostic) bool { return d.Code == "TFCK_IGNORE" }); got != tc.viable {
			t.Errorf("%+v: unused directive diagnostic = %t", tc, got)
		}
	}
}

func TestReportNodePrivacy(t *testing.T) {
	for _, tc := range []struct {
		name, nullability  string
		value              cty.Value
		sensitive, private bool
		known              bool
	}{
		{"unknown", "maybe_null", cty.UnknownVal(cty.String), false, false, false},
		{"refined", "non_null", cty.UnknownVal(cty.String).RefineNotNull(), false, false, false},
		{"string", "non_null", cty.StringVal("value"), false, false, true},
		{"null", "null", cty.NullVal(cty.String), false, false, true},
		{"marked child", "redacted", cty.ObjectVal(bindings{"a": cty.StringVal("value").Mark("sensitive")}), true, true, true},
		{"environment", "redacted", cty.StringVal("value"), false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &session{}
			if tc.name == "environment" {
				s.environment = map[string]string{"TF_VAR_sample": "private"}
			}
			n := s.node("local.Z", tc.value, hcl.Range{}, []string{"var.data"})
			if n.Nullability != tc.nullability || n.Known != tc.known || n.Sensitive != tc.sensitive || (n.Type == "redacted") != tc.private || n.Range.File != "" || n.Address != "local.Z" {
				t.Fatalf("wrong trace metadata: %+v", n)
			}
		})
	}
}

func TestReportNestedModuleCall(t *testing.T) {
	const src, addr = "../common/main.tf", "module.a.module.b.terraform_data.sample"
	outer := Location{File: "outer.tf", Line: 1}
	inner := Location{File: "inner.tf", Line: 2}
	s := &session{address: addr, seen: map[string]bool{}, moduleCalls: map[string]moduleCallSite{
		"module.a":          {dir: "../common", root: outer},
		"module.a.module.b": {dir: "../common", root: inner},
	}}
	at := hcl.Range{Filename: src, Start: hcl.InitialPos, End: hcl.InitialPos}
	d := s.addDetails(provider.Details{}, "TFCK_REFERENCE", "error", "undeclared reference", at, hcl.Range{})
	if d.ModuleCall != inner || len(d.Related) != 0 {
		t.Fatalf("finding should point to the closest call, got %+v", d)
	}
}
