package source

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/testutil"
)

// literal is a file with one schema literal. Each field is forced to replace
// unless it is written out.
func literal(mentions string, fields ...string) string {
	var out strings.Builder
	out.WriteString("package p\nvar _ = []string{" + mentions + "}\nvar _ = map[string]*schema.Schema{\n")
	for _, f := range fields {
		name, text, ok := strings.Cut(f, "=")
		if !ok {
			text = "{Type: schema.TypeString, Optional: true, ForceNew: true}"
		}
		out.WriteString("\"" + name + "\": " + text + ",\n")
	}
	return out.String() + "}\n"
}

func TestSourceSchemaChoice(t *testing.T) {
	const kept = "={Type: schema.TypeString, Optional: true}"
	const q = `"x_queue"`
	all := []string{"a", "b", "c", "d"}
	replaced := func(names ...string) []string { return names }
	for _, tc := range []struct {
		name  string
		typ   string
		files map[string]string
		want  []string // Arguments that replace the resource.
	}{
		{"half of the names in a named file", "x_queue", map[string]string{"s/queue.go": literal(q, "a", "b")}, replaced("a", "b")},
		{"less than half", "x_queue", map[string]string{"s/queue.go": literal(q, "a")}, nil},
		{"unnamed file needs more", "x_queue", map[string]string{"s/other.go": literal("", "a", "b"), "s/reg.go": "package p\nvar _ = " + q}, nil},
		{"unnamed file with most names", "x_queue", map[string]string{"s/other.go": literal("", "a", "b", "c"), "s/reg.go": "package p\nvar _ = " + q}, replaced("a", "b", "c")},
		{"registered two levels above", "x_queue", map[string]string{"s/t/u/queue.go": literal("", "a", "b", "c"), "s/reg.go": "package p\nvar _ = " + q}, replaced("a", "b", "c")},
		{"registered too far above", "x_queue", map[string]string{"s/t/u/v/queue.go": literal("", "a", "b", "c"), "s/reg.go": "package p\nvar _ = " + q}, nil},
		{"type named elsewhere", "x_queue", map[string]string{"s/queue.go": literal("", "a", "b", "c", "d"), "t/reg.go": "package p\nvar _ = " + q}, nil},
		{"name built at run time", "x_queue", map[string]string{"s/queue.go": literal("", all...)}, all},
		{"run time needs the file name", "x_queue", map[string]string{"s/other.go": literal("", all...)}, nil},
		{"run time needs almost all names", "x_queue", map[string]string{"s/queue.go": literal("", "a", "b", "c")}, nil},
		{"mention outranks the file name", "x_queue", map[string]string{"s/queue.go": literal("", all...), "s/b.go": literal(q, "a"+kept, "b"+kept, "c"+kept, "d"+kept)}, nil},
		{"file name breaks a tie", "x_queue", map[string]string{"s/queue.go": literal(q, all...), "s/b.go": literal(q, "a"+kept, "b"+kept, "c"+kept, "d"+kept)}, all},
		{"better overlap wins", "x_queue", map[string]string{"s/a.go": literal(q, all...), "s/b.go": literal(q, "a"+kept, "b"+kept)}, all},
		{"equals must agree", "x_queue", map[string]string{"s/a.go": literal(q, all...), "s/b.go": literal(q, "a", "b"+kept, "c", "d")}, replaced("a", "c", "d")},
		{"equal without a field", "x_queue", map[string]string{"s/a.go": literal(q, "a", "b", "c"), "s/b.go": literal(q, "a", "b", "d")}, replaced("a", "b")},
		{"migration", "x_queue", map[string]string{"s/queue_migrate.go": literal(q, all...)}, nil},
		{"data source file", "x_queue", map[string]string{"s/queue_data_source.go": literal(q, all...)}, nil},
		{"mostly other values", "x_queue", map[string]string{"s/queue.go": literal(q, "a", "b", "c={}", "d={}", "e={}")}, nil},
		{"half are fields", "x_queue", map[string]string{"s/queue.go": literal(q, "a", "b", "c={}", "d={}")}, replaced("a", "b")},
		{"outputs count as fields", "x_queue", map[string]string{"s/queue.go": literal(q, "a", "b", "c={}", "d={}", "e={Computed: true}", "f={Computed: true}")}, replaced("a", "b")},
		{"adjusted in a loop", "x_queue", map[string]string{"s/queue.go": literal(q, all...), "s/z.go": "package p\nvar _ = " + q + "\nfunc f() { s.ForceNew = false }"}, nil},
		{"another type is adjusted", "x_queue", map[string]string{"s/queue.go": literal(q, all...), "s/z.go": "package p\nfunc f() { s.ForceNew = false }"}, all},
	} {
		tc.files["go.mod"] = "module example.com/provider\n"
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, tc.files), map[string][]string{tc.typ: all}, nil)
		if err != nil || !slices.Equal(got[tc.typ].Replace, tc.want) {
			t.Errorf("%s: %v %v, want %v", tc.name, got[tc.typ].Replace, err, tc.want)
		}
	}
}

func TestSourceDataSources(t *testing.T) {
	const s = "={Type: schema.TypeString, Optional: true, ForceNew: true, ValidateFunc: validation.StringIsNotEmpty}"
	source := "import \"" + validationPackage + "\"\n"
	want := map[string][]Limit{"a": {{Kind: "length_range", Min: 1, Max: 1<<63 - 1}}}
	for _, tc := range []struct {
		name, file, mentions string
		found                bool
	}{
		{"by type", "s/data_source_x_queue.go", "", true},
		{"by service", "s/data_source_queue.go", "", true},
		{"by mention", "s/queue_data_source.go", `"x_queue"`, true},
		{"resource file", "s/queue.go", `"x_queue"`, false},
		{"another data source", "s/data_source_other.go", "", false},
	} {
		text := strings.Replace(literal(tc.mentions, "a"+s), "package p\n", "package p\n"+source, 1)
		files := map[string]string{tc.file: text, "s/reg.go": "package p\nvar _ = \"x_queue\"\nfunc f() { d.SetNew(\"out\", 1) }"}
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"data.x_queue": {"a"}}, nil)
		facts := got["data.x_queue"]
		// Nothing of a data source is planned, so only limits remain.
		if err != nil || (facts.Limits != nil) != tc.found || tc.found && !reflect.DeepEqual(facts, Facts{Defaults: facts.Defaults, Limits: want}) || len(facts.Defaults) != 0 {
			t.Errorf("%s: %+v %v", tc.name, facts, err)
		}
	}
}

func TestSourceAgreementAndAdjustments(t *testing.T) {
	const head = "package p\nimport \"" + validationPackage + "\"\nvar _ = \"x_queue\"\n"
	schema := func(block, limit, def, force, group string) string {
		return head + `var _ = map[string]*schema.Schema{
	"name": {Type: schema.TypeString, Optional: true, Default: ` + def + `, ForceNew: ` + force + `, ValidateFunc: ` + limit + `, ConflictsWith: []string{` + group + `}},
	"other": {Type: schema.TypeString, Optional: true},
	"rule": {Type: schema.TypeList, Optional: true, Elem: &schema.Resource{Schema: map[string]*schema.Schema{` + block + `}}},
}
`
	}
	const limit = "validation.StringIsNotEmpty"
	limits := []Limit{{Kind: "length_range", Min: 1, Max: 1<<63 - 1}}
	both := []Limit{limits[0], {Kind: "conflicts_with", Fields: []string{"other"}}}
	inner := `"n": {Type: schema.TypeInt, Optional: true, Default: 2, ForceNew: true, ValidateFunc: validation.IntAtMost(3)}, "gone": {Type: schema.TypeInt, Optional: true}`
	base := schema(inner, limit, "1", "true", `"other"`)
	names := map[string][]string{"x_queue": {"name", "other", "rule"}}
	read := func(files map[string]string) Facts {
		t.Helper()
		files["go.mod"] = "module example.com/provider\n"
		got, _, err := Read(t.Context(), testutil.SourceArchive(t, files), names, nil)
		if err != nil {
			t.Fatal(err)
		}
		return got["x_queue"]
	}
	check := func(name string, got, want Facts) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v\nwant %+v", name, got, want)
		}
	}
	full := Facts{
		Replace:  []string{"name", "rule.n"},
		Defaults: map[string]string{"name": "1", "other": "", "rule": "", "rule.n": "2"},
		Limits:   map[string][]Limit{"name": both, "rule.n": {{Kind: "integer_range", Min: -1 << 63, Max: 3}}},
		Integers: []string{"rule.gone", "rule.n"},
	}
	check("same twice", read(map[string]string{"s/a.go": base, "s/b.go": base}), full)
	differs := schema(`"n": {Type: schema.TypeInt, Optional: true, Default: 5}`, "validation.StringLenBetween(1, 2)", "9", "false", "")
	check("disagreement", read(map[string]string{"s/a.go": base, "s/b.go": differs}), Facts{Defaults: map[string]string{"other": "", "rule": ""}, Integers: []string{"rule.n"}})
	adjust := func(field string) map[string]string {
		return map[string]string{"s/a.go": base, "s/z.go": "package p\nvar _ = \"x_queue\"\nfunc f() { s." + field + " = nil }"}
	}
	for _, field := range []string{"ValidateFunc", "ValidateDiagFunc", "ConflictsWith", "ExactlyOneOf", "AtLeastOneOf", "RequiredWith"} {
		want := full
		want.Limits = nil
		check(field, read(adjust(field)), want)
	}
	want := full
	want.Defaults = map[string]string{}
	check("Default", read(adjust("Default")), want)
	want = full
	want.Replace = nil
	check("ForceNew", read(adjust("ForceNew")), want)
	check("unrelated", read(adjust("Description")), full)

	// Planned results come from files that name the type, once each.
	want = full
	want.Planned = []string{"out", "z"}
	check("planned", read(map[string]string{
		"s/a.go": base,
		"s/b.go": "package p\nvar _ = \"x_queue\"\nfunc f() { d.SetNew(\"z\", 1); d.SetNew(\"out\", 1); d.SetNew(\"out\", 2); d.SetNew(\"one\"); SetNew(\"bare\", 1); d.Set(\"set\", 1); d.SetNew(unknown, 1) }",
		"s/c.go": "package p\nfunc f() { d.SetNew(\"elsewhere\", 1) }",
	}), want)
}

func TestSourceHelpersAndNesting(t *testing.T) {
	const module = "example.com/provider"
	files := map[string]string{
		"go.mod":         "module " + module + "\n",
		"names/names.go": "package names\nconst Size = \"size\"\nconst (\nNumber = 1\nMode = \"mode\"\nx, y\n)\nconst typed int\nvar a, b = f()\nvar c, d = 1\n",
		"s/queue.go": `package s
import (n "` + module + `/names"; "` + module + `/vendored")
var _ = "x_queue"
const kind = "kind"
func same(forced bool) *schema.Schema {
	if forced { return &schema.Schema{Type: schema.TypeString, Optional: true, Default: 1} }
	_ = func() *schema.Schema { return &schema.Schema{Type: schema.TypeString, Optional: true, ForceNew: true, Default: 9} }
	return &schema.Schema{Type: schema.TypeString, Optional: true, Default: 1}
}
func differs(forced bool) *schema.Schema {
	if forced { return &schema.Schema{Type: schema.TypeString, Optional: true, ForceNew: true, Default: 1, ValidateFunc: validation.StringIsNotEmpty} }
	return &schema.Schema{Type: schema.TypeString, Optional: true, Default: 2}
}
func empty() *schema.Schema { return }
func outside() *schema.Schema
func loop() *schema.Schema { return loop() }
func rules() map[string]*schema.Schema { return map[string]*schema.Schema{"inner": {Type: schema.TypeInt, Optional: true, ForceNew: true}} }
func twice() map[string]*schema.Schema { x(); return map[string]*schema.Schema{"lost": {Type: schema.TypeInt, Optional: true}} }
func cycle() map[string]*schema.Schema { return cycle() }
var _ = map[string]*schema.Schema{
	n.Size:     same(true),
	n.Mode:     differs(true),
	kind:       empty(),
	"outside":  outside(),
	"loop":     loop(),
	"missing":  missing(),
	"vendored": vendored.Forced(),
	"block":    {Type: schema.TypeList, Optional: true, Elem: &schema.Resource{Schema: rules()}},
	"long":     {Type: schema.TypeList, Optional: true, Elem: &schema.Resource{Schema: twice()}},
	"cycle":    {Type: schema.TypeList, Optional: true, Elem: &schema.Resource{Schema: cycle()}},
	"object": schema.ListNestedAttribute{NestedObject: schema.NestedAttributeObject{
		Attributes: map[string]schema.Attribute{"attr": schema.StringAttribute{Required: true, Default: stringdefault.StaticString("d")}, "out": schema.StringAttribute{Computed: true}, "junk": 1},
	}},
	"blocks": schema.ListNestedBlock{NestedObject: schema.NestedBlockObject{
		Blocks: map[string]schema.Block{"sub": schema.SingleNestedBlock{Attributes: map[string]schema.Attribute{"deep": schema.StringAttribute{Optional: true, Default: stringdefault.StaticString("e")}}}},
	}},
	"positional": {Optional: true, Elem: &schema.Resource{1}},
	"badlist":    {Optional: true, Elem: map[string]int{1}},
	"scalar":     {Type: schema.TypeList, Optional: true, Elem: schema.TypeString},
}
`,
		"vendor/" + module + "/vendored/v.go": "package vendored\nfunc Forced() *schema.Schema { return &schema.Schema{Type: schema.TypeString, Optional: true, ForceNew: true} }\n",
	}
	names := []string{"size", "mode", "kind", "outside", "loop", "missing", "vendored", "block", "long", "cycle", "object", "blocks", "positional", "badlist", "scalar"}
	got, _, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{"x_queue": names}, nil)
	want := Facts{
		Replace:  []string{"block.inner", "vendored"},
		Integers: []string{"block.inner"},
		Defaults: map[string]string{
			"size": "1", "vendored": "", "block": "", "long": "", "cycle": "", "object": "", "object.attr": `"d"`,
			"blocks": "", "blocks.sub.deep": `"e"`, "positional": "", "badlist": "", "scalar": "",
		},
	}
	if err != nil || !reflect.DeepEqual(got["x_queue"], want) {
		t.Fatalf("got %+v %v\nwant %+v", got["x_queue"], err, want)
	}
}

func TestSourceArchiveEntries(t *testing.T) {
	forced := literal(`"x_queue"`, "a")
	entries := []struct {
		name string
		kind byte
		text string
	}{
		{"go.mod", tar.TypeReg, "module example.com/provider\n"},
		{"s/", tar.TypeDir, ""},
		{"s/link.go", tar.TypeSymlink, ""},
		{"s/queue_test.go", tar.TypeReg, forced},
		{"s/queue.txt", tar.TypeReg, forced},
		{"s/queue.go", tar.TypeReg, forced + strings.Repeat(" ", maxFile+1-len(forced))},
	}
	archive := func(extra string, size int) []byte {
		var out bytes.Buffer
		z, _ := gzip.NewWriterLevel(&out, gzip.NoCompression) // Fast with the large entry.
		w := tar.NewWriter(z)
		add := func(name string, kind byte, text string) {
			h := &tar.Header{Name: "root/" + name, Typeflag: kind, Mode: 0600, Size: int64(len(text))}
			if kind == tar.TypeSymlink {
				h.Linkname = "queue.go"
			}
			if w.WriteHeader(h) != nil {
				t.Fatal("cannot write the archive")
			}
			if _, err := w.Write([]byte(text)); err != nil {
				t.Fatal(err)
			}
		}
		for _, e := range entries {
			add(e.name, e.kind, e.text)
		}
		if extra != "" {
			add("s/queue.go", tar.TypeReg, extra+strings.Repeat(" ", max(0, size-len(extra))))
		}
		if w.Close() != nil || z.Close() != nil {
			t.Fatal("cannot write the archive")
		}
		return out.Bytes()
	}
	names := map[string][]string{"x_queue": {"a"}}
	read := func(ctx context.Context, data []byte) (map[string]Facts, error) {
		got, _, err := Read(ctx, bytes.NewReader(data), names, nil)
		return got, err
	}
	if got, err := read(t.Context(), archive("", 0)); err != nil || len(got) != 0 {
		t.Fatal("read a skipped entry", got, err)
	}
	if got, err := read(t.Context(), archive(forced, len(forced))); err != nil || len(got["x_queue"].Replace) != 1 {
		t.Fatal("skipped a source file", got, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	var plain bytes.Buffer
	z := gzip.NewWriter(&plain)
	z.Write([]byte(strings.Repeat("not a tar", 100)))
	z.Close()
	var cut bytes.Buffer // The last file ends early.
	z = gzip.NewWriter(&cut)
	w := tar.NewWriter(z)
	w.WriteHeader(&tar.Header{Name: "root/s/queue.go", Typeflag: tar.TypeReg, Mode: 0600, Size: 100})
	w.Write([]byte("package p"))
	z.Close()
	for name, tc := range map[string]struct {
		ctx  context.Context
		data []byte
	}{"canceled": {canceled, archive(forced, 0)}, "not a tar": {t.Context(), plain.Bytes()}, "cut": {t.Context(), cut.Bytes()}} {
		if got, err := read(tc.ctx, tc.data); err != errUnreadable || got != nil {
			t.Error(name, got, err)
		}
	}
}
