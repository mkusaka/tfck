package builtin

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/zclconf/go-cty/cty"
)

func TestUnknownArguments(t *testing.T) {
	m := Functions("")
	unk := func(t typ) value { return cty.UnknownVal(t) }
	list := func(v ...value) value { return cty.ListVal(v) }
	letters := list(cty.StringVal("a"), cty.StringVal("b"))
	numbers := cty.MapVal(map[string]value{"a": cty.NumberIntVal(1)})
	object := cty.ObjectVal(map[string]value{"a": cty.True})
	for _, tc := range []struct {
		name string
		args []value
		want value
	}{
		{"cidrsubnet", []value{cty.StringVal("10.0.0.0/24"), cty.NumberIntVal(-1), cty.NumberIntVal(0)}, unk(str)},
		{"alltrue", []value{list(unk(boolean), cty.True)}, unk(boolean)},
		{"anytrue", []value{list(unk(boolean), cty.False)}, unk(boolean)},
		{"lookup", []value{unk(cty.Map(num)), cty.StringVal("a")}, unk(num)},
		{"lookup", []value{numbers, unk(str)}, unk(num)},
		{"lookup", []value{object, unk(str)}, cty.DynamicVal},
		{"index", []value{list(unk(str), cty.StringVal("b")), cty.StringVal("b")}, unk(num)},
		{"matchkeys", []value{letters, list(unk(str), cty.StringVal("k")), letters}, unk(cty.List(str))},
		{"matchkeys", []value{letters, letters, list(unk(str))}, unk(cty.List(str))},
		{"bcrypt", []value{unk(str)}, unk(str)},
		{"bcrypt", []value{cty.StringVal("x"), cty.NumberIntVal(31)}, unk(str)},
		{"bcrypt", []value{cty.StringVal("x"), unk(num)}, unk(str)},
		{"bcrypt", []value{cty.StringVal(strings.Repeat("x", 72))}, unk(str)},
		{"rsadecrypt", []value{unk(str), cty.StringVal("-----BEGIN X-----")}, unk(str)},
		{"pathexpand", []value{cty.StringVal("~/a")}, unk(str)},
	} {
		got, err := m[tc.name].Call(tc.args)
		if err != nil {
			t.Errorf("%s(%#v): %v", tc.name, tc.args, err)
			continue
		}
		got, _ = got.Unmark()
		if got.IsKnown() || !got.Type().Equals(tc.want.Type()) {
			t.Errorf("%s(%#v) = %#v, want unknown %#v", tc.name, tc.args, got, tc.want.Type())
		}
	}
	for _, args := range [][]value{
		{cty.StringVal("x"), cty.NumberIntVal(4), cty.NumberIntVal(4)},
		{cty.StringVal("x"), cty.NumberIntVal(32)},
	} {
		if _, err := m["bcrypt"].Call(args); err == nil {
			t.Errorf("bcrypt(%#v) succeeded", args)
		}
	}
	if _, err := m["rsadecrypt"].Call([]value{cty.StringVal("dGVzdA=="), cty.StringVal("no envelope")}); err == nil {
		t.Error("rsadecrypt accepted a key without a PEM header")
	}
}

func TestSensitivity(t *testing.T) {
	m := Functions("")
	call := func(name string, args ...value) value {
		t.Helper()
		v, err := m[name].Call(args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return v
	}
	x := cty.StringVal("x")
	maybe := marks.Maybe(x, "sensitive")
	if v := call("issensitive", maybe); v.IsKnown() {
		t.Errorf("possibly sensitive: %#v", v)
	}
	if v := call("issensitive", maybe.Mark("sensitive")); v != cty.True {
		t.Errorf("certainly sensitive: %#v", v)
	}
	v := call("nonsensitive", x.Mark("sensitive").Mark("ephemeral"))
	if v.HasMark("sensitive") || !v.HasMark("ephemeral") {
		t.Errorf("nonsensitive: %#v", v)
	}
}

// A set whose elements may coincide has no definite length.
func TestUncertainSetLength(t *testing.T) {
	m := Functions("")
	a, u := cty.StringVal("a"), cty.UnknownVal(str)
	for name, args := range map[string][]value{
		"toset":      {cty.TupleVal([]value{a, u})},
		"setunion":   {cty.SetVal([]value{a}), cty.SetVal([]value{u})},
		"setproduct": {cty.SetVal([]value{a, u}), cty.SetVal([]value{a})},
	} {
		got, err := m[name].Call(args)
		if err != nil || !got.Type().IsSetType() || got.IsKnown() {
			t.Errorf("%s = %#v %v", name, got, err)
		}
	}
	convert, diags := hclsyntax.ParseExpression([]byte("convert([\"a\", u], set(string))"), "case.tf", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatal(diags)
	}
	got, diags := convert.Value(&hcl.EvalContext{Functions: m, Variables: map[string]value{"u": u}})
	if diags.HasErrors() || got.IsKnown() {
		t.Errorf("convert = %#v %s", got, diags)
	}
	// Sets with a definite length, null and unknown sets next to an unknown
	// value stay as they are.
	in := cty.TupleVal([]value{u, cty.SetVal([]value{a, cty.StringVal("b")}), cty.SetVal([]value{u}), cty.NullVal(cty.Set(str)), cty.UnknownVal(cty.Set(str))})
	if got := NormalizeSetLengths(in); !got.RawEquals(in) {
		t.Errorf("NormalizeSetLengths = %#v", got)
	}
}

func TestExternalModuleFiles(t *testing.T) {
	top := t.TempDir()
	root, mod := filepath.Join(top, "root"), filepath.Join(top, "mod")
	for _, dir := range []string{root, mod} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(mod, "a.txt"), []byte("A"), 0600); err != nil {
		t.Fatal(err)
	}
	m := ModuleScope(root, "../mod", nil)
	for _, path := range []string{"../mod/a.txt", "./../mod/a.txt"} {
		got, err := m["file"].Call([]value{cty.StringVal(path)})
		if err != nil || !got.RawEquals(cty.StringVal("A")) {
			t.Errorf("file(%q) = %#v %v", path, got, err)
		}
	}
	for _, path := range []string{"../mod", "../mod/"} {
		got, err := m["fileset"].Call([]value{cty.StringVal(path), cty.StringVal("*")})
		if err != nil || !got.RawEquals(cty.SetVal([]value{cty.StringVal("a.txt")})) {
			t.Errorf("fileset(%q) = %#v %v", path, got, err)
		}
	}
	for _, path := range []string{"../other/a.txt", "../mod/../other", mod + "x"} {
		got, err := m["file"].Call([]value{cty.StringVal(path)})
		if err != nil || got.IsKnown() {
			t.Errorf("file(%q) = %#v %v, want unknown", path, got, err)
		}
	}
	// Only a module outside the root gets a second filesystem root.
	// A copy below the root at the same path must not answer for it.
	nested := filepath.Join(root, mod)
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "a.txt"), []byte("B"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{".", mod} {
		got, err := ModuleScope(root, dir, new(Reads))["file"].Call([]value{cty.StringVal(filepath.Join(mod, "a.txt"))})
		if err != nil || got.IsKnown() {
			t.Errorf("module %q: %#v %v, want unknown", dir, got, err)
		}
	}
}

func TestFileLimits(t *testing.T) {
	dir := t.TempDir()
	for name, size := range map[string]int{"max": maxFile, "over": maxFile + 1} {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0600); err != nil {
			t.Fatal(err)
		}
	}
	f := Functions(dir)["filemd5"]
	for name, known := range map[string]bool{"max": true, "over": false} {
		got, err := f.Call([]value{cty.StringVal(name)})
		if err != nil || got.IsKnown() != known {
			t.Errorf("filemd5(%s) = %#v %v", name, got, err)
		}
	}
}

// Entries that cannot be read as regular files never crash or invent names.
func TestFilesetIrregular(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "o"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "closed"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(dir, "self")); err != nil {
		t.Fatal(err)
	}
	f := Functions(dir)["fileset"]
	got, err := f.Call([]value{cty.StringVal("."), cty.StringVal("*")})
	if err != nil || !got.HasElement(cty.StringVal("a")).True() || got.HasElement(cty.StringVal("self")).True() {
		t.Errorf("fileset = %#v %v", got, err)
	}
	// Terraform lists a link to a file outside, and fails on a broken one.
	for _, target := range []string{filepath.Join(outside, "o"), "nothing"} {
		if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		if got, err := f.Call([]value{cty.StringVal("."), cty.StringVal("*")}); err != nil || got.IsKnown() {
			t.Errorf("fileset with a link to %s = %#v %v, want unknown", target, got, err)
		}
		if err := os.Remove(filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
	}
	// Access errors say nothing about the matches. Root can open "closed".
	got, err = f.Call([]value{cty.StringVal("a/x"), cty.StringVal("*")})
	if err != nil || got.IsKnown() && got.LengthInt() != 0 {
		t.Errorf("fileset below a file = %#v %v", got, err)
	}
	if os.Geteuid() != 0 {
		got, err = f.Call([]value{cty.StringVal("closed"), cty.StringVal("*")})
		if err != nil || got.IsKnown() {
			t.Errorf("fileset of a closed directory = %#v %v, want unknown", got, err)
		}
	}
}

// Terraform follows links to directories, which can lead outside.
func TestFilesetLinkedDirectories(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	for _, name := range []string{filepath.Join(dir, "real", "x"), filepath.Join(outside, "x")} {
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"out": outside, "in": "real"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	f := Functions(dir)["fileset"]
	for pattern, known := range map[string]bool{"out/*": false, "out/x": false, "in/*": false, "*/x": false, "**/x": false, "**": false, "real/*": true, "r*/x": true, "*": false, "nothing/*": true} {
		if got, err := f.Call([]value{cty.StringVal("."), cty.StringVal(pattern)}); err != nil || got.IsKnown() != known {
			t.Errorf("%s = %#v %v, want known: %v", pattern, got, err, known)
		}
	}
}

// A link further down matters only to patterns that get there.
func TestFilesetLinkBelow(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub", "real"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "real", "x"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "sub", "in")); err != nil {
		t.Fatal(err)
	}
	f := Functions(dir)["fileset"]
	for pattern, known := range map[string]bool{"*/x": true, "*": true, "sub/*": true, "sub/real/x": true, "sub/r*/x": true, "sub/*/x": false, "*/*/x": false, "sub/in/x": false, "**": false, "sub/**": false, "**/x": false} {
		if got, err := f.Call([]value{cty.StringVal("."), cty.StringVal(pattern)}); err != nil || got.IsKnown() != known {
			t.Errorf("%s = %#v %v, want known: %v", pattern, got, err, known)
		}
	}
}

// An unknown argument never makes a valid call fail.
func TestCallsWithUnknownArguments(t *testing.T) {
	m := Functions("")
	samples := []value{
		cty.DynamicVal, cty.UnknownVal(str), cty.UnknownVal(num), cty.UnknownVal(cty.List(str)), cty.UnknownVal(cty.Set(str)), cty.UnknownVal(cty.Map(str)),
		cty.StringVal("a"), cty.ListVal([]value{cty.StringVal("a")}), cty.EmptyTupleVal, cty.EmptyObjectVal, cty.NullVal(dyn),
		cty.UnknownVal(str).RefineNotNull(), cty.UnknownVal(cty.List(str)).RefineNotNull(), cty.DynamicVal.Mark("sensitive"),
	}
	for _, name := range []string{"coalesce", "length"} {
		for _, a := range samples {
			for _, b := range samples {
				args := []value{a, b}
				if name == "length" {
					args = args[:1]
				}
				var types []typ
				for _, v := range args {
					types = append(types, v.Type())
				}
				want, err := m[name].ReturnType(types)
				if err != nil || name == "length" && (a.IsNull() || a.Type() == num) {
					continue
				}
				got, err := m[name].Call(args)
				known := !slices.ContainsFunc(args, func(v value) bool { u, _ := v.Unmark(); return !u.IsWhollyKnown() })
				if err != nil && !known || err == nil && want != dyn && !got.Type().Equals(want) {
					t.Errorf("%s(%#v) = %#v, %v", name, args, got, err)
				}
			}
		}
	}
}

// What coalesce returns depends on the first argument that can win.
func TestCoalesceUnknown(t *testing.T) {
	a, list := cty.StringVal("a"), cty.ListVal([]value{cty.StringVal("a")})
	null, maybe, some := cty.NullVal(str), cty.UnknownVal(str), cty.UnknownVal(str).RefineNotNull()
	lists := cty.UnknownVal(cty.List(str))
	for _, tc := range []struct {
		name string
		args []value
		want value
	}{
		{"known", []value{a, maybe}, a},
		{"text before an unknown type", []value{a, cty.DynamicVal}, a},
		{"null and empty are skipped", []value{null, cty.StringVal(""), a}, a},
		{"maybe null", []value{maybe, a}, some},
		{"maybe empty", []value{some, a}, some},
		{"list that is not null", []value{lists.RefineNotNull(), list}, lists.RefineNotNull()},
		{"list that can be null", []value{lists, list}, lists.RefineNotNull()},
		{"type of a later argument", []value{cty.TupleVal([]value{a}), cty.DynamicVal}, cty.DynamicVal},
		{"unknown type", []value{cty.DynamicVal, cty.DynamicVal}, cty.DynamicVal},
	} {
		got, err := Functions("")["coalesce"].Call(tc.args)
		if err != nil || !got.RawEquals(tc.want) {
			t.Errorf("%s: got %#v, %v, want %#v", tc.name, got, err, tc.want)
		}
	}
}

func TestExcerptFiles(t *testing.T) {
	excerpt := &Reads{Excerpt: true}
	watched := excerpt.Watch(func(Look, func() [32]byte) {})
	for _, reads := range []*Reads{excerpt, &watched} {
		m := ModuleScope(t.TempDir(), ".", reads)
		for name, want := range map[string]value{"file": cty.UnknownVal(str), "filebase64": cty.UnknownVal(str), "templatefile": cty.DynamicVal, "fileexists": cty.False} {
			args := []value{cty.StringVal("absent")}
			if name == "templatefile" {
				args = append(args, cty.EmptyObjectVal)
			}
			if got, err := m[name].Call(args); err != nil || !got.RawEquals(want) {
				t.Errorf("%s: %#v, %v", name, got, err)
			}
		}
	}
	if _, err := ModuleScope(t.TempDir(), ".", new(Reads))["file"].Call([]value{cty.StringVal("absent")}); err == nil {
		t.Error("an absent file of a configuration")
	}
}

func TestWatchedReads(t *testing.T) {
	root := t.TempDir()
	digests := map[Look][32]byte{}
	reads := new(Reads)
	watched := reads.Watch(func(at Look, digest func() [32]byte) { digests[at] = digest() })
	call := func(name string, args ...value) {
		_, _ = ModuleScope(root, ".", &watched)[name].Call(args)
	}
	text := cty.StringVal("a")
	seen := func(write func()) [32]byte {
		t.Helper()
		write()
		*reads, digests = Reads{}, map[Look][32]byte{}
		call("file", text)
		if len(digests) != 1 {
			t.Fatal(digests)
		}
		for at, first := range digests {
			delete(digests, at)
			if watched.Repeat(at); digests[at] != first {
				t.Error("another result for", at)
			}
			return first
		}
		return [32]byte{}
	}
	put := func(content string) func() {
		return func() {
			if err := os.WriteFile(filepath.Join(root, "a"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	absent, one, other := seen(func() {}), seen(put("one")), seen(put("other"))
	unread := seen(put(strings.Repeat("x", maxFile+1)))
	if absent == one || one == other || unread == one || unread == absent {
		t.Error("results with the same digest")
	}
	digests = map[Look][32]byte{}
	call("templatefile", text, cty.EmptyObjectVal)
	put("other")()
	*reads = Reads{}
	for at, first := range digests {
		if watched.Repeat(at); digests[at] == first {
			t.Error("another template has the same digest")
		}
	}
}
