package lsp

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/pattern"
	"github.com/mkusaka/tfck/internal/selector"
	"github.com/zclconf/go-cty/cty"
)

func TestSymbolTree(t *testing.T) {
	root, open := openFixture(t, map[string]string{
		"a.tf": `# First line.
// Second line.
resource "kind_obj" "item" {
  value = "not a symbol value"
  dynamic "slot" {
    for_each = []
    content {
      description = "not documentation"
      attr = { nested = true }
    }
  }
  literal "one" "two" { a = 1 }
  nested {
    content { no = false }
  }
}
locals {
  entry = 3
}
variable "secret" {
  sensitive = true
  default = "private"
}
output "secret" {
  sensitive = true
  value = "private"
}
`,
		"z.tf.json":              `{"output":{"first":{"value":1}},"variable":{"second":{"type":"string"}},"locals":{"third":3}}`,
		"mod.tfvars":             `entry = 9`,
		"tests/check.tftest.hcl": `run "check" { command = plan }`,
		"a-other.tf":             `output "unrelated" { value = 1 }`,
	})
	w := open()
	for _, tc := range []struct {
		s    string
		want []string
	}{
		{"resource:has(dynamic)", []string{"kind_obj.item"}},
		{"resource > dynamic > content", []string{"kind_obj.item.slot.content"}},
		{"run", nil},
		{"literal[@type=one]", nil},
		{"one", nil},
		{"item", nil},
		{"slot[attr.nested=true]", []string{"kind_obj.item.slot"}},
		{"slot[content.attr.nested=true]", nil},
		{"resource[unrelated.a=1]", nil},
		{"nested[no=false]", nil},
		{"resource[nested.content.no=false]", []string{"kind_obj.item"}},
		{"resource[nested.content]", []string{"kind_obj.item"}},
		{"local[@type=entry]", nil},
	} {
		q := Query{Selector: must(selector.Parse(tc.s))}
		var got []string
		result, _ := w.Select(q, true)
		for _, h := range result.Hits {
			got = append(got, h.Symbols[0].Address)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.s, got, tc.want)
		}
	}
	all := must(w.Select(Query{All: true, Selector: must(selector.Parse("*"))}, true))
	var jsonOrder []string
	for _, h := range all.Hits {
		s := h.Symbols[0]
		switch s.File {
		case "z.tf.json":
			jsonOrder = append(jsonOrder, s.Address)
		case "a.tf":
			if s.Address == "kind_obj.item" && (s.Docs != "First line.\nSecond line." || s.Value != "") {
				t.Errorf("resource summary: docs %q, value %q", s.Docs, s.Value)
			}
			if s.Name == "secret" && (s.Default != "" || s.Value != "") {
				t.Errorf("sensitive value in metadata: %v", s)
			}
		case "mod.tfvars":
			t.Fatal("assignment treated as declaration")
		}
	}
	if !slices.Equal(jsonOrder, []string{"output.first", "var.second", "local.third"}) {
		t.Errorf("JSON order: %v", jsonOrder)
	}
	h := must(w.Select(Query{File: filepath.Join(root, "a.tf"), Line: 7, Column: 5}, true)).Hits[0]
	if got := h.Symbols[0]; got.Kind != "content" || got.Docs != "" || got.URL != "" {
		t.Errorf("nested metadata: %+v", got)
	}
	for _, tc := range []struct {
		file         string
		line, column int
		want         string
	}{
		{"a-other.tf", 1, 1, "output.unrelated"}, {"z.tf.json", 1, 13, "output.first"}, {"tests/check.tftest.hcl", 1, 1, ""}, {"not-found/deep/missing.tf", 1, 1, ""},
	} {
		n := w.p.at(root, Query{File: filepath.Join(root, tc.file), Line: tc.line, Column: tc.column})
		if n == nil && tc.want != "" || n != nil && n.address() != tc.want {
			t.Errorf("position %s:%d:%d: %v, want %s", tc.file, tc.line, tc.column, n, tc.want)
		}
	}
	for _, line := range []int{-1, 100} {
		if got := w.p.at(root, Query{File: filepath.Join(root, "a.tf"), Line: line, Column: 1}); got != nil {
			t.Fatalf("out-of-bounds cursor: %v", got)
		}
	}
}

func TestSymbolSourceRanges(t *testing.T) {
	idx := &index{document: newDocument("prefix ./module tail")}
	n := &blockNode{idx: idx, block: &hcl.Block{DefRange: hcl.Range{Start: hcl.Pos{Byte: 7}}}, end: 15}
	for _, tc := range []struct {
		r    span
		want bool
	}{
		{span{Start: position{0, 7}}, true}, {span{Start: position{0, 6}}, false}, {span{Start: position{0, 14}}, true},
		{span{Start: position{0, 15}}, false}, {span{Start: position{1, 0}}, false},
	} {
		if got := idx.within(tc.r, n); got != tc.want {
			t.Errorf("within %v: %v", tc.r, got)
		}
	}
	n.block.DefRange.Start.Byte = 0
	if n.idx.within(span{Start: position{1, 0}}, n) {
		t.Error("invalid range accepted for first block")
	}
	if got := n.text(hcl.StaticExpr(cty.NullVal(cty.String), hcl.Range{End: hcl.Pos{Byte: 6}})); got != "prefix" {
		t.Errorf("null expression did not fall back to source: %q", got)
	}
	if got := n.text(index2ValueWithError{hcl.StaticExpr(cty.StringVal("ignored"), hcl.Range{End: hcl.Pos{Byte: 6}})}); got != "prefix" {
		t.Errorf("value with errors rendered as %q", got)
	}
	for _, tc := range []struct {
		a, z int
		want string
	}{{0, 6, "prefix"}, {16, len(idx.text), "tail"}, {-1, 6, ""}, {2, 100, ""}, {8, 7, ""}} {
		r := hcl.Range{Start: hcl.Pos{Byte: tc.a}, End: hcl.Pos{Byte: tc.z}}
		if got := n.text(hcl.StaticExpr(cty.UnknownVal(cty.String), r)); got != tc.want {
			t.Errorf("text %d:%d = %q", tc.a, tc.z, got)
		}
	}
}

func TestSelectionSpans(t *testing.T) {
	root, open := openFixture(t, map[string]string{
		"main.tf": `module "child" {
  source = "./child"
  input = 7
}
output "one" { value = [module.child.result, var.root, var.root] }
variable "root" {}
`,
		"child/main.tf": `variable "input" {}
output "result" { value = var.input }
`,
		"child/other.tf.json": `{"variable":{"json":{}}}`,
		"not-native.tf.json":  `input = 8`,
		"only.tfvars":         `root = 1`,
		"env/preview.tfvars":  `root = 2`,
	})
	w := open()
	q := Query{Pattern: must(pattern.Parse(`[$FIRST, $$$REST]`))}
	s := must(w.Select(q, true))
	if len(s.Hits) != 1 {
		t.Fatalf("list matches: %v", s.Hits)
	}
	h := s.Hits[0]
	var addrs []string
	for _, n := range h.Symbols {
		addrs = append(addrs, n.Address)
	}
	if h.Declares || h.In != "output.one" || !slices.Equal(addrs, []string{"module.child", "output.result", "var.root"}) || h.MetaVariables.Single["FIRST"].Text != "module.child.result" || len(h.MetaVariables.Multi["REST"]) != 2 {
		t.Fatalf("list metadata: %+v; symbols %v", h, addrs)
	}
	q = Query{Selector: must(selector.Parse(`variable#input`))}
	s = must(w.Select(q, true))
	if len(s.Hits) != 1 || !s.Hits[0].Declares || !s.Overlaps(filepath.Join(root, "main.tf"), 3, 11, 3, 12) || !s.Overlaps(filepath.Join(root, "child", "main.tf"), 2, 31, 2, 32) || s.Overlaps(filepath.Join(root, "only.tfvars"), 1, 1, 1, 5) {
		t.Fatalf("selection did not include exact uses: %+v", s.Hits)
	}
	byInput := must(w.Select(Query{File: filepath.Join(root, "env", "preview.tfvars"), Line: 1, Column: 2}, true))
	if len(byInput.Hits) != 1 || byInput.Hits[0].Symbols[0].Address != "var.root" {
		t.Fatalf("input position missed the parent declaration: %v", byInput.Hits)
	}
	all := must(w.Select(Query{All: true}, false))
	if all.Overlaps(filepath.Join(root, "main.tf"), 3, 3, 3, 12) || !slices.Equal(all.Dirs, []string{root, filepath.Join(root, "child")}) {
		t.Fatalf("all selection: %v", all.Dirs)
	}
	w.p.scan = []string{filepath.Join(root, "child"), root, root}
	if got := must(w.Select(Query{Pattern: must(pattern.Parse(`output $NAME`))}, false)); !slices.Equal(got.Dirs, []string{root, filepath.Join(root, "child")}) {
		t.Fatalf("result directories were not sorted and distinct: %v", got.Dirs)
	}
	arg := must(w.Select(Query{Pattern: must(pattern.Parse(`input = $X`))}, true))
	if len(arg.Hits) != 1 || arg.Hits[0].Lines != "  input = 7" || len(arg.Hits[0].Symbols) != 1 || arg.Hits[0].Symbols[0].Address != "var.input" {
		t.Fatalf("module argument match: %+v", arg.Hits)
	}
	w.p.within = func(path string) bool { return filepath.Base(path) != "main.tf" }
	if got, _ := w.Select(Query{Pattern: must(pattern.Parse(`input = $X`))}, false); len(got.Hits) != 0 {
		t.Fatal("matched an excluded file")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w = OpenWorkspace(ctx, root, []string{root}, []string{root}, func(string) bool { return true })
	for _, q := range []Query{{All: true}, {Pattern: must(pattern.Parse(`input = $X`))}} {
		if got, _ := w.Select(q, false); len(got.Hits) != 0 {
			t.Fatal("selected after cancellation")
		}
	}
}

func TestDeleteAcrossNativeInputs(t *testing.T) {
	const vars = `variable "gone" {}

variable "also_gone" {}

variable "keep" {}
`
	files := map[string]string{
		"child/main.tf": vars,
		"main.tf": `module "child" {
  source = "./child"
  gone = 1
  also_gone = 2
  keep = 3
}
`,
		"child/env/data.tfvars": "gone = 4\nalso_gone = 5\nkeep = 6\n",
	}
	root, open := openFixture(t, files)
	w := open()
	q := Query{Selector: must(selector.Parse(`variable#gone, variable#also_gone`))}
	c := must(w.Delete(q))
	byFile := map[string][]Edit{}
	for _, ed := range c.Edits {
		byFile[ed.File] = append(byFile[ed.File], ed)
	}
	if len(byFile) != 3 {
		t.Fatalf("deletion files: %v", slices.Sorted(maps.Keys(byFile)))
	}
	for file, edits := range byFile {
		got := must(apply(files[file], edits))
		if strings.Contains(got, "gone") || !strings.Contains(got, "keep") {
			t.Errorf("bad patch for %s: %s", file, got)
		}
	}
	if got := must(apply(vars, byFile["child/main.tf"])); got != "variable \"keep\" {}\n" {
		t.Errorf("blank lines left at start: %q", got)
	}
	if _, err := w.Rewrite(Query{Pattern: must(pattern.Parse(`keep = $X`))}, `keep = {`); err == nil || !strings.Contains(err.Error(), "no longer be valid") {
		t.Fatalf("accepted invalid rewrite: %v", err)
	}
	for _, tc := range []struct {
		pattern        string
		edits, skipped int
	}{
		{`resource "thing" "named"`, 1, 0},
		{`resource "thing" "named" { x = $X }`, 0, 1},
	} {
		_, open := openFixture(t, map[string]string{"resource.tf": `resource "thing" "named" {
  x = 1
  y = 2
}`})
		got, err := open().Delete(Query{Pattern: must(pattern.Parse(tc.pattern))})
		if err != nil || len(got.Edits) != tc.edits || len(got.Skipped) != tc.skipped {
			t.Errorf("delete %s: %+v, %v", tc.pattern, got, err)
		}
	}
	_, openUses := openFixture(t, map[string]string{"uses.tf": `variable "v" {}
locals { use = var.v }
locals { unrelated = 1 }
`})
	for _, tc := range []struct {
		selector string
		succeeds bool
	}{{`variable#v, local#use`, true}, {`variable#v, local#unrelated`, false}} {
		_, err := openUses().Delete(Query{Selector: must(selector.Parse(tc.selector))})
		if (err == nil) != tc.succeeds {
			t.Errorf("delete %s: %v", tc.selector, err)
		}
	}
	empty := &index{document: newDocument("")}
	p := w.p
	path := filepath.Join(root, "missing.tf")
	if got := p.changes(root, object{"changes": map[string][]object{fileURI(path): {{"range": empty.extent(0, 0), "newText": "x"}}}}); len(got.Edits) != 0 {
		t.Fatal("edit for missing file")
	}
}

func TestOutermostSpans(t *testing.T) {
	h := func(path string, a, z int, partial bool) hit {
		return hit{path: path, Match: pattern.Match{Span: pattern.Span{Start: a, End: z}, Partial: partial}}
	}
	first, second, partial, inner, newFile := h("a", 0, 4, false), h("a", 4, 6, false), h("a", 7, 8, true), h("a", 1, 3, false), h("b", 1, 2, false)
	for _, header := range []bool{false, true} {
		got, skipped := outermost([]hit{newFile, inner, partial, second, first}, header)
		want := []hit{first, second}
		var omitted []hit
		if header {
			want = append(want, partial)
		} else {
			omitted = []hit{partial}
		}
		want = append(want, newFile)
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(skipped, omitted) {
			t.Errorf("header %v: %+v, skip %+v", header, got, skipped)
		}
	}
}

func TestUnusedModuleCallers(t *testing.T) {
	root, open := openFixture(t, map[string]string{
		"a/main.tf.json": `{"module":{"opaque":{"source":"../modules/opaque"}}}`,
		"b/main.tf": `module "opaque" { source = "../modules/opaque" }
module "ordinary" {
  source = "../modules/ordinary"
  input = 2
}
module "remote" { source = "vendor/name/provider" }
module "missing" {
  source = "../not-present"
  input = local.ordinary
}
locals { ordinary = true }
output "l" { value = local.ordinary }
output "r" { value = module.remote }
`,
		"modules/opaque/main.tf": `output "keep" { value = 0 }`,
		"modules/ordinary/main.tf": `variable "input" { default = 1 }
variable "defaulted" { default = 2 }
output "unused" { value = var.input }
output "defaulted" { value = var.defaulted }
`,
		"modules/ordinary/test.tfvars.json": `{}`,
		"modules/ordinary/test.tftest.hcl": `run "test" {
  assert {
    condition = output.defaulted == 2
    error_message = "unexpected value"
  }
}
`,
		"modules/standalone/main.tf":          "terraform {\n  required_providers {}\n}\n",
		"modules/standalone/terraform.tfvars": "",
		"modules/tested/main.tf": `output "present" { value = 1 }
resource "terraform_data" "tracked" {
  lifecycle { prevent_destroy = true }
}
`,
		"modules/tested/tests/basic.tftest.hcl": `run "verify" { command = plan }`,
	})
	w := open()
	got := w.Unused()
	sel, _ := w.Select(Query{Selector: must(selector.Parse("lifecycle:unused"))}, false)
	if len(sel.Hits) != 0 {
		t.Fatal("an unused module does not make anonymous blocks separately unused")
	}
	for _, tc := range []struct {
		dir   string
		names []string
	}{
		{"opaque", []string{"output.keep"}}, {"ordinary", []string{"output.unused", "var.defaulted"}}, {"standalone", nil}, {"tested", []string{""}},
	} {
		names := slices.Sorted(maps.Keys(got[filepath.Join(root, "modules", tc.dir)]))
		if !slices.Equal(names, tc.names) {
			t.Errorf("%s: idle %q, want %q", tc.dir, names, tc.names)
		}
	}
}

func TestCompletionDetails(t *testing.T) {
	root, open := openFixture(t, map[string]string{"main.tf": `module "first" { source = "./one" }
module "second" { source = "./two" }
`, "one/main.tf": `output "shared" {
  description = "first output"
  value = 1
}`,
		"two/main.tf": `output "shared" {
  description = "second output"
  value = 2
}`})
	w := open()
	completer := func(string, map[string][]byte, string, []string, []string) []Argument {
		return []Argument{{Name: "argument", Type: "number", Default: "2", Limit: "at least 1"}}
	}
	got := must(w.Complete(Query{}, root, "locals { x = module.first.sh", completer))
	if len(got) != 1 || got[0].Text != "shared" || got[0].Docs != "first output" || got[0].Declared == nil || got[0].Declared.File != "one/main.tf" {
		t.Fatalf("output completion had wrong declaration: %v", got)
	}
	got = must(w.Complete(Query{}, root, `resource "kind" "name" { ar`, completer))
	if len(got) != 1 || got[0].Text != "argument" || got[0].Detail != "number" || got[0].Docs != "limit: at least 1\ndefault: 2" {
		t.Fatalf("schema completion lost details: %v", got)
	}
}

func TestProviderDocScope(t *testing.T) {
	_, open := openFixture(t, map[string]string{"main.tf": `resource "cloud_type" "one" {
  required_providers { cloud = { source = "ignored/wrong" } }
}
terraform {
  required_providers {
    cloud = { source = "community/cloud" }
  }
}
resource "cloud_type" "two" { provider = other.alias }
`})
	hits := must(open().Select(Query{Selector: must(selector.Parse("resource"))}, true)).Hits
	var docs []string
	for _, h := range hits {
		docs = append(docs, h.Symbols[0].URL)
	}
	if !slices.Equal(docs, []string{"https://registry.terraform.io/providers/community/cloud/latest/docs/resources/type", "https://registry.terraform.io/providers/hashicorp/other/latest/docs/resources/type"}) {
		t.Fatalf("documentation points to wrong provider: %v", docs)
	}
}

func FuzzSymbolFormats(f *testing.F) {
	f.Add(uint16(7), int32(12), true)
	f.Add(uint16(0), int32(-1), false)
	f.Fuzz(func(t *testing.T, id uint16, value int32, hidden bool) {
		name := fmt.Sprintf("input_%d", id)
		native := fmt.Sprintf("variable %q {\n  type = number\n  default = %d\n  sensitive = %t\n}\noutput \"result\" { value = %d }", name, value, hidden, value)
		json := fmt.Sprintf(`{"variable":{%q:{"type":"number","default":%d,"sensitive":%t}},"output":{"result":{"value":%d}}}`, name, value, hidden, value)
		for filename, source := range map[string]string{"main.tf": native, "main.tf.json": json} {
			m := must(loadModule(t.Context(), newSnapshot().With(map[string]any{filename: newDocument(source)}), []string{filename}))
			p := &project{ctx: t.Context(), modules: map[string]*module{".": m}, dirs: []string{"."}}
			nodes := p.nodes(".", ".")
			if len(nodes) != 2 {
				t.Fatalf("unexpected symbol count in %s: %d", filename, len(nodes))
			}
			v, o := nodes[0].symbol(), nodes[1].symbol()
			want := fmt.Sprint(value)
			if v.Address != "var."+name || v.Type != "number" || hidden && v.Default != "" || !hidden && v.Default != want || o.Address != "output.result" || o.Value != want {
				t.Fatalf("incorrect summaries in %s: %+v, %+v", filename, v, o)
			}
		}
	})
}

func FuzzSourceEdits(f *testing.F) {
	f.Add("😀a", "change", uint8(0), uint8(1))
	f.Add("one\ntwo\n", "", uint8(3), uint8(6))
	f.Fuzz(func(t *testing.T, text, replacement string, a, z uint8) {
		if len(text)+len(replacement) > 1024 || !utf8.ValidString(text) {
			return
		}
		points := []int{0}
		for i := range text {
			if i > 0 {
				points = append(points, i)
			}
		}
		if len(text) > 0 {
			points = append(points, len(text))
		}
		i, j := points[int(a)%len(points)], points[int(z)%len(points)]
		i, j = min(i, j), max(i, j)
		p := place("", "x.tf", text, i)
		if byteOffset(text, p.Line, p.Column) != i {
			t.Fatalf("source position did not round trip: %v", p)
		}
		edit := Edit{Old: text[i:j], New: replacement, start: i, end: j}
		got, err := apply(text, []Edit{edit})
		if err != nil || got != text[:i]+replacement+text[j:] {
			t.Fatalf("edit did not round trip: %q, %v", got, err)
		}
		if i < j {
			edit.Old += "!"
			if _, err := apply(text, []Edit{edit}); err == nil {
				t.Fatal("stale edit was applied")
			}
			first, last := removal(text, i, j)
			if first < 0 || first > i || last < j || last > len(text) {
				t.Fatalf("removal lost its original range: %d:%d for %d:%d", first, last, i, j)
			}
		}
	})
}

func TestUnusedLocalGraph(t *testing.T) {
	const n = 24
	prng := rand.New(rand.NewPCG(13, 71))
	for trial := range 6 {
		var src strings.Builder
		parents := make([][]int, n)
		live := make([]bool, n)
		src.WriteString("locals {\n")
		for i := range n {
			fmt.Fprintf(&src, "  n%d = [0", i)
			for j := range i {
				if prng.IntN(6) == 0 {
					parents[i] = append(parents[i], j)
					fmt.Fprintf(&src, ", local.n%d", j)
				}
			}
			src.WriteString("]\n")
		}
		src.WriteString("}\n")
		var mark func(int)
		mark = func(i int) {
			if live[i] {
				return
			}
			live[i] = true
			for _, j := range parents[i] {
				mark(j)
			}
		}
		for i := range n {
			if prng.IntN(7) == 0 {
				mark(i)
				fmt.Fprintf(&src, "output \"o%d\" { value = local.n%d }\n", i, i)
			}
		}
		root, open := openFixture(t, map[string]string{"main.tf": src.String()})
		got := open().Unused()[root]
		want := map[string]bool{}
		for i, used := range live {
			if !used {
				want[fmt.Sprintf("local.n%d", i)] = true
			}
		}
		keys := map[string]bool{}
		for k := range got {
			keys[k] = true
		}
		if !reflect.DeepEqual(keys, want) {
			t.Fatalf("trial %d: got %v, want %v", trial, keys, want)
		}
	}
}
