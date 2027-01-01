package analysis

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func factx2Module(t *testing.T, opt Options) *module {
	t.Helper()
	if opt.Provider == nil {
		reg, err := provider.Load("", "")
		if err != nil {
			t.Fatal(err)
		}
		opt.Provider = reg
	}
	s := &session{Options: opt.withShared(), rootDir: opt.Root, ctx: t.Context(), seen: map[string]bool{}, sources: map[string][]byte{}, budget: 100}
	m := s.newModule(nil, ".", "", map[string]input{})
	if err := m.read(); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestModuleArgumentAttribution(t *testing.T) {
	for _, tc := range []struct{ name, child, arg, expansion, wantCode, wantAddress, wantCertainty string }{
		{"missing remote input", "example/remote/local", "var.missing", "", "TFCK_REFERENCE", "module.child", "definite"},
		{"virtual remote input", "example/remote/local", "var.missing", "count = var.n", "TFCK_REFERENCE", "module.child", "possible"},
		{"undeclared input", "./child", "local.number", "", "TFCK_INPUT", "", "definite"},
		{"bad undeclared input", "./child", "var.missing", "", "TFCK_REFERENCE", "module.child", "definite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := childSnapshot(t, fmt.Sprintf(`variable "n" { type = number }
locals { number = 1 }
module "child" {
 source = %q
 %s
 extra = %s
}
output "unrelated" { value = local.number }
`, tc.child, tc.expansion, tc.arg))
			opt.Files["child/main.tf"] = []byte(`output "number" { value = 1 }`)
			var found bool
			for _, d := range check(t, opt).Diagnostics {
				if d.Code == tc.wantCode && d.Range.Line == 6 {
					found = true
					if tc.wantAddress != "" && d.Address != tc.wantAddress || d.Certainty != tc.wantCertainty || d.Severity != "error" {
						t.Errorf("wrong blame or certainty: %+v", d)
					}
				}
			}
			if !found {
				t.Errorf("missing %s at module argument: %+v", tc.wantCode, check(t, opt).Diagnostics)
			}
		})
	}
}

func TestModuleTraceDependencies(t *testing.T) {
	opt := childSnapshot(t, `locals { root_input = 2 }
module "child" {
 source = "./child"
 input = local.root_input
}
output "result" { value = module.child.number }
`)
	opt.Files["child/main.tf"] = []byte(`variable "input" { type = number }
output "number" { value = var.input }
`)
	want := map[string][]string{"module.child": {"local.root_input"}, "module.child.output.number": {"module.child.var.input"}, "output.result": {"module.child"}}
	for _, n := range check(t, opt).Nodes {
		if deps, ok := want[n.Address]; ok {
			if !slices.Equal(n.Dependencies, deps) || !n.Known {
				t.Errorf("%s dependencies %v (known=%t), want %v", n.Address, n.Dependencies, n.Known, deps)
			}
			delete(want, n.Address)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing nodes: %v", want)
	}
	opt.Trace = false
	if r := check(t, opt); len(r.Nodes) != 0 {
		t.Errorf("unrequested trace: %+v", r.Nodes)
	}
}

func TestModuleProjectionUsesOnlySelectedInstance(t *testing.T) {
	for _, meta := range []struct{ mode, first, last string }{
		{"count = 3", "[0]", "[2]"}, {`for_each = { first = 0, middle = 1, last = 2 }`, ".first", `.last`},
		{`for_each = { first = 0, middle = 1, last = 2 }`, `["first"]`, `["last"]`},
	} {
		opt := childSnapshot(t, fmt.Sprintf(`module "child" {
 source = "./child"
 %s
 selector = %s
 next = module.child%s.independent
}
output "result" { value = module.child%s.dependent }
`, meta.mode, map[bool]string{true: "count.index", false: "each.value"}[meta.first == "[0]"], meta.first, meta.last))
		opt.Files["child/main.tf"] = []byte(`variable "selector" { type = number }
variable "next" { type = number }
output "independent" { value = var.selector + 5 }
output "dependent" { value = var.selector + var.next }
`)
		opt.Query = "module.child" + meta.last + ".dependent == 7 ? true : null"
		r := check(t, opt)
		if r.Errors != 0 || r.Answer == nil || !r.Answer.Known || r.Answer.Nullability != "non_null" {
			t.Errorf("%s: answer %+v, diagnostics %+v", meta.mode, r.Answer, r.Diagnostics)
		}
	}
}

func TestTraceAndQueryRespectNullability(t *testing.T) {
	opt := snapshot(t, `variable "record" {
 nullable = false
 type = object({ key = optional(string, "fallback") })
}
variable "hidden" {
 type = number
 nullable = false
 sensitive = true
}
`)
	opt.Query = "var.record.key"
	r := check(t, opt)
	if r.Answer == nil || r.Answer.Type != "string" || r.Answer.Nullability != "non_null" {
		t.Fatalf("query lost optional default: %+v; %+v", r.Answer, r.Diagnostics)
	}
	for _, n := range r.Nodes {
		if n.Address == "var.hidden" && (!n.Sensitive || n.Nullability != "redacted" || n.Origin != "") {
			t.Errorf("private node leaked facts: %+v", n)
		}
	}
}

func TestModuleReadTracksNonlocalState(t *testing.T) {
	for _, settings := range []string{"", "backend \"local\" {}", "cloud {}", "state_store \"example\" {}"} {
		m := factx2Module(t, snapshot(t, "terraform {\n"+settings+"\n}"))
		if m.hasBackend != (settings != "") {
			t.Errorf("%q: hasBackend=%t", settings, m.hasBackend)
		}
	}
}

func TestModuleReadRejectsNotADirectory(t *testing.T) {
	opt := snapshot(t, `locals { n=1 }`)
	file := filepath.Join(opt.Root, "file")
	if err := os.WriteFile(file, []byte("not a module"), 0600); err != nil {
		t.Fatal(err)
	}
	opt.Root = file
	if _, err := Analyze(t.Context(), opt); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disk error was swallowed: %v", err)
	}
}

func TestNonModuleDependencyVariants(t *testing.T) {
	opt := snapshot(t, `ephemeral "sample_value" "token" { count = 1 }
data "terraform_remote_state" "current" { backend = "local" }
resource "terraform_data" "valid" {
 depends_on = [data.terraform_remote_state.current, ephemeral.sample_value.token[0]]
}
resource "terraform_data" "data_attribute" {
 depends_on = [data.terraform_remote_state.current.outputs]
}
resource "terraform_data" "ephemeral_attribute" {
 depends_on = [ephemeral.sample_value.token[0].value]
}
resource "terraform_data" "ephemeral_partial" { depends_on = [ephemeral.sample_value] }
resource "terraform_data" "data_partial" { depends_on = [data.terraform_remote_state] }
`)
	want := map[string]bool{"data_attribute": true, "ephemeral_attribute": true, "ephemeral_partial": true, "data_partial": true}
	for _, d := range check(t, opt).Diagnostics {
		if d.Code != "TFCK_META" || !strings.HasPrefix(d.Message, "depends_on") {
			continue
		}
		name := strings.TrimPrefix(d.Address, "terraform_data.")
		if !want[name] {
			t.Errorf("unexpected depends_on finding: %+v", d)
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Errorf("missing depends_on findings: %v", want)
	}
}

func TestChildLoadHandlesCanceledAndMissingContexts(t *testing.T) {
	opt := childSnapshot(t, `module "child" { source = "./child" }`)
	opt.Files["child/main.tf"] = []byte(`output "v" { value = 1 }`)
	m := factx2Module(t, opt)
	b := m.items["module.child"].block
	for _, src := range []string{`null`, `var.path`, `["./child"]`, `"./missing"`} {
		a := &hcl.Attribute{Name: "source", Expr: block2Expr(t, src)}
		if got := m.loadChild(b, hcl.Attributes{"source": a}, nil); got != nil {
			t.Errorf("loaded invalid source %s", src)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m.ctx = ctx
	if v := m.resolve("module.child"); !v.RawEquals(cty.DynamicVal) || len(m.children) != 0 {
		t.Errorf("canceled expansion loaded child: %v", v)
	}
}
