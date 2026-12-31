package analysis

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/quick"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

func TestReportIdentifiers(t *testing.T) {
	for _, name := range []string{"", "_", "é", "漢字", "valid-name2", "1bad", "-bad", "a.b", "a/b", "a\nb"} {
		if identifier(name) != hclsyntax.ValidIdentifier(name) {
			t.Fatalf("identifier mismatch %q", name)
		}
	}
	if err := quick.Check(func(name string) bool { return identifier(name) == hclsyntax.ValidIdentifier(name) }, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateJSONAddresses(t *testing.T) {
	files := map[string][]byte{"main.tf.json": []byte(`{
 "locals":{"probe/private":"probe-value","invalid.name":1},
 "variable":{"probe.variable":{"default":"probe-value"}},
 "resource":{"demo":{"x":{"probe/private":"probe-value"}}}
 }`)}
	r := check(t, Options{Trace: true, Root: t.TempDir(), Files: files})
	names := 0
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_NAME" {
			names++
		}
	}
	if names != 4 {
		t.Fatalf("expected four invalid identifiers, got %d", names)
	}
	for _, value := range []any{r.Nodes, r.Diagnostics} {
		data, err := json.Marshal(value)
		if err != nil || strings.Contains(string(data), "probe") {
			t.Fatal("unexpected source content")
		}
	}
}

func TestReportLocationBoundary(t *testing.T) {
	s := session{address: "invalid/probe", seen: map[string]bool{}}
	for _, file := range []string{"src/../../probe.tf", "../src/../probe.tf", "/probe.tf", "..//probe.tf", "../C:\\probe.tf", "C:\\probe.tf", "dir\\probe.tf", "dir\nprobe.tf", "x:probe.tf", "../", "../."} {
		r := hcl.Range{Filename: file}
		if s.loc(r).File != "<source>" {
			t.Fatal("unexpected path in location")
		}
		n := s.node("bad/probe", cty.StringVal("probe"), r, []string{"unsafe/probe"})
		if n.Address != "<redacted>" || n.Dependencies[0] != "<redacted>" {
			t.Fatal("unexpected path in address")
		}
		s.add("TEST", "warning", "test", r)
	}
	if s.report.Diagnostics[0].Address != "<redacted>" {
		t.Fatal("unexpected path in diagnostic")
	}
	for _, file := range []string{"modules/child/main.tf", "../probe.tf", "../../modules/child/main.tf"} {
		if got := s.loc(hcl.Range{Filename: file}).File; got != file {
			t.Fatal(got)
		}
	}
}

func TestSymlinkedModuleExcluded(t *testing.T) {
	root := t.TempDir()
	external := t.TempDir()
	if err := os.WriteFile(filepath.Join(external, "main.tf"), []byte("locals { sample = 1 }"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(root, "child")); err != nil {
		t.Skip("Symlinks unavailable")
	}
	r := check(t, Options{Root: root, Trace: true, Files: map[string][]byte{"main.tf": []byte(`module "example" { source = "./child" }`)}})
	if r.Deferred != 1 || r.Diagnostics[0].Code != "TFCK_MODULE" {
		t.Fatal("expected unavailable module")
	}
}

func TestIncrementalNullability(t *testing.T) {
	o := snapshot(t, "")
	cache := new(SyntaxCache)
	o.Files["use.tf"] = []byte(`locals { result = try(var.config.label, "fallback") }`)
	for _, nullable := range []string{"true", "false", "true", "false", "true"} {
		o.Files["main.tf"] = []byte("variable \"config\" {\n type = object({label = optional(string)})\n default = {}\n nullable = " + nullable + "\n}")
		o.Cache = nil
		full := check(t, o)
		o.Cache = cache
		if !reflect.DeepEqual(full, check(t, o)) {
			t.Fatal("cached analysis diverged")
		}
		dead := false
		for _, d := range full.Diagnostics {
			dead = dead || d.Code == "TFCK_TRY"
		}
		if dead != (nullable == "false") {
			t.Fatal("stale fallback reachability", nullable)
		}
	}
}
