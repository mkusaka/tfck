package analysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

func TestBaseFindingsUseHead(t *testing.T) {
	const old = `variable "removed" { type = string }`
	const retained = `output "kept" { value = 1 }`
	const backend = "terraform {\nbackend \"local\" {}\n}\n"
	const provider = "provider \"terraform\" {}\n"
	for _, tc := range []struct{ name, before, after string }{
		{"reusable", "", ""},
		{"provider added", "", provider},
		{"provider removed", provider, ""},
		{"backend added", "", backend},
		{"backend removed", backend, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := languageTree(t, map[string]string{"old.tf": tc.before + old})
			root := languageTree(t, map[string]string{"new.tf": tc.after + retained})
			r := check(t, Options{Root: root, Base: base, Query: "local.missing"})
			iface, query := 0, 0
			for _, d := range r.Diagnostics {
				switch d.Code {
				case "TFCK_INTERFACE":
					iface++
					if d.Range.File != "new.tf" || d.Range.Line != 1 || d.Certainty != "possible" || !strings.HasSuffix(d.Message, ": removed") {
						t.Errorf("bad interface change: %+v", d)
					}
				case "TFCK_REFERENCE":
					query++
					if d.Certainty != "definite" {
						t.Errorf("comparison made query conditional: %+v", d)
					}
				}
			}
			if (iface == 1) != (tc.name == "reusable") || iface > 1 || query != 1 {
				t.Fatalf("wrong findings: %+v", r.Diagnostics)
			}
		})
	}
}

func TestUnmovedTargets(t *testing.T) {
	res := func(name, args string) string {
		return "resource \"terraform_data\" " + fmt.Sprintf("%q", name) + " {\n" + args + "\n}\n"
	}
	mod := func(name, source string) string { return fmt.Sprintf("module %q { source = %q }\n", name, source) }
	const key = "terraform_data.old"
	for _, tc := range []struct {
		name       string
		base, head map[string]string
		moved      []string
		actual     string
	}{
		{"stable tie", map[string]string{"main.tf": res("old", "input = 1")}, map[string]string{"main.tf": res("z", "input = 1") + res("a", "input = 1")}, []string{"moved { from = " + key + ", to = terraform_data.a }"}, ""},
		{"existing candidate", map[string]string{"main.tf": res("old", "input = 1") + res("kept", "input = 1")}, map[string]string{"main.tf": res("kept", "input = 1")}, nil, ""},
		{"still present", map[string]string{"main.tf": res("old", "input = 1")}, map[string]string{"main.tf": res("old", "input = 1") + res("new", "input = 1")}, nil, ""},
		{"same name required across modules", map[string]string{"main.tf": res("old", "input = 1")}, map[string]string{"main.tf": mod("child", "./child"), "child/main.tf": res("new", "input = 1")}, nil, ""},
		{"opaque before", map[string]string{"main.tf": mod("child", "example/sample/local") + res("old", "input = 1")}, map[string]string{"main.tf": mod("child", "./child"), "child/main.tf": res("old", "input = 1")}, nil, ""},
		{"opaque after", map[string]string{"main.tf": mod("child", "./child"), "child/main.tf": res("old", "input = 1")}, map[string]string{"main.tf": mod("child", "example/sample/local") + res("old", "input = 1")}, nil, ""},
		{"arg names must match", map[string]string{"main.tf": res("old", "input = \"\"")}, map[string]string{"main.tf": res("new", "triggers_replace = \"\"")}, nil, ""},
		{"different nested blocks", map[string]string{"main.tf": res("old", `provisioner "local-exec" { command = "old" }`)}, map[string]string{"main.tf": res("new", `provisioner "local-exec" { command = "new" }`)}, nil, ""},
		{"exactly half matches", map[string]string{"main.tf": res("old", "input = 1\ntriggers_replace = 2")}, map[string]string{"main.tf": res("new", "input = 1\ntriggers_replace = 3")}, []string{"moved { from = " + key + ", to = terraform_data.new }"}, ""},
		{"no expansion at head", map[string]string{"main.tf": res("old", "for_each = { old = 1 }")}, map[string]string{"main.tf": res("old", "")}, []string{"Add moved blocks for the instances to keep"}, "no expansion"},
		{"known expansion at head", map[string]string{"main.tf": res("old", "")}, map[string]string{"main.tf": res("old", "for_each = { new = 1 }")}, []string{"Add moved blocks for the instances to keep"}, "for_each"},
		{"sibling module", map[string]string{"main.tf": mod("outer", "./outer"), "outer/main.tf": mod("inner", "../inner"), "inner/main.tf": res("old", "input = 1")}, map[string]string{"main.tf": res("old", "input = 1")}, []string{"moved { from = module.outer.module.inner.terraform_data.old, to = " + key + " }"}, ""},
		{"module not matched across parents", map[string]string{"main.tf": mod("child", "example/sample/local")}, map[string]string{"main.tf": mod("outer", "./outer"), "outer/main.tf": mod("child", "example/sample/local")}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := check(t, Options{Root: languageTree(t, tc.head), Base: languageTree(t, tc.base)})
			var got []string
			for _, d := range r.Diagnostics {
				if d.Code == "TFCK_UNMOVED" {
					got = append(got, d.Suggestion)
					if d.Certainty != "possible" || d.Severity != "warning" || d.Actual != tc.actual {
						t.Errorf("bad move finding: %+v", d)
					}
				}
			}
			if !slices.Equal(got, tc.moved) {
				t.Fatalf("got %q, want %q", got, tc.moved)
			}
		})
	}
}

func TestBaseInterfacePreservesCompatibleInputs(t *testing.T) {
	const old = "variable \"name\" {\n type = string\n default = \"old\"\n}\n"
	var removed strings.Builder
	var names []string
	for i := range 8 {
		name := fmt.Sprintf("gone%d", i)
		names = append(names, name)
		fmt.Fprintf(&removed, "variable %q { type = string }\n", name)
	}
	base := languageTree(t, map[string]string{"main.tf": old + removed.String()})
	root := languageTree(t, map[string]string{"main.tf": strings.Replace(old, `"old"`, `"new"`, 1)})
	r := check(t, Options{Root: root, Base: base})
	want := "Removed variables since the base revision, which breaks callers that use them: " + strings.Join(names, ", ")
	if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "TFCK_INTERFACE" || r.Diagnostics[0].Message != want {
		t.Fatalf("changing a compatible default does not break the interface: %+v", r.Diagnostics)
	}
}

func TestCompareInvalidModuleSources(t *testing.T) {
	base := languageTree(t, map[string]string{"main.tf": `module "m" { source = "./child" }`, "child/main.tf": ""})
	for _, expr := range []string{"null", "1", "var.missing"} {
		t.Run(expr, func(t *testing.T) {
			head := languageTree(t, map[string]string{"main.tf": fmt.Sprintf("module \"m\" { source = %s }\nresource \"terraform_data\" \"r\" {}\nimport {\n to = terraform_data.r\n id = \"item\"\n}\n", expr)})
			r := check(t, Options{Root: head, Base: base})
			for _, d := range r.Diagnostics {
				if d.Code == "TFCK_UNMOVED" || d.Code == "TFCK_EVAL" {
					t.Fatalf("made a claim about an invalid source: %+v", d)
				}
			}
		})
	}
}

func TestSimilarityMatchesNamedArguments(t *testing.T) {
	entry := func(src string) *objectEntry {
		src = "resource \"terraform_data\" \"sample\" {\n" + src + "\n}"
		f, ds := hclsyntax.ParseConfig([]byte(src), "main.tf", hcl.InitialPos)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		return &objectEntry{block: f.Body.(*hclsyntax.Body).Blocks[0].AsHCLBlock(), owner: &module{session: &session{sources: map[string][]byte{"main.tf": []byte(src)}}}}
	}
	for _, tc := range []struct {
		a, b  string
		score float64
	}{
		{"input = 1", "input = 2", 0},
		{"input = 1", "replacement = 1", 0},
		{"b {}", "c {}", 0},
		{"b {}", "b {}", 1},
		{"input=1\nfrom=0", "input = 1\nfrom = 2", 0.5},
	} {
		if got := similarity(entry(tc.a), entry(tc.b)); got != tc.score {
			t.Errorf("%q vs %q: got %v want %v", tc.a, tc.b, got, tc.score)
		}
	}
}
