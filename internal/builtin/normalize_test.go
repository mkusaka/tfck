package builtin

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

// TestNormalizeSets compares with a transformation of every part.
func TestNormalizeSets(t *testing.T) {
	general := func(v value) value {
		out, _ := cty.Transform(v, func(_ cty.Path, item value) (value, error) {
			u, marks := item.Unmark()
			if !u.Type().IsSetType() || !u.IsKnown() || u.IsNull() || u.Length().IsKnown() {
				return item, nil
			}
			_, all := item.UnmarkDeep()
			return cty.UnknownVal(u.Type()).Refine().NotNull().CollectionLengthLowerBound(1).CollectionLengthUpperBound(u.LengthInt()).NewValue().WithMarks(marks, all), nil
		})
		return out
	}
	random := rand.New(rand.NewPCG(7, 9))
	var build func(depth int) value
	build = func(depth int) value {
		if depth == 0 || random.IntN(5) == 0 {
			return []value{cty.StringVal("a"), cty.StringVal("b"), cty.UnknownVal(str), cty.StringVal("c").Mark("sensitive"), cty.NullVal(str)}[random.IntN(5)]
		}
		a := build(depth - 1)
		b := a
		if c := build(depth - 1); c.Type().Equals(a.Type()) {
			b = c
		}
		v := []func() value{
			func() value { return cty.SetVal([]value{a}) }, func() value { return cty.SetVal([]value{a, b}) }, func() value { return cty.ListVal([]value{a, b}) }, func() value { return cty.TupleVal([]value{a, build(depth - 1)}) },
			func() value { return cty.MapVal(map[string]value{"x": a, "y": b}) }, func() value { return cty.ObjectVal(map[string]value{"x": a, "y": build(depth - 1)}) },
		}[random.IntN(6)]()
		if random.IntN(6) == 0 {
			v = v.Mark("sensitive")
		}
		return v
	}
	changed := 0
	for range 5000 {
		v := build(3)
		got, want := NormalizeSetLengths(v), general(v)
		if !got.RawEquals(want) {
			t.Fatalf("%#v:\n got %#v\nwant %#v", v, got, want)
		}
		if !got.RawEquals(v) {
			changed++
		}
	}
	if changed < 200 {
		t.Fatal("too few sets of uncertain size", changed)
	}
}

// Calls that share Reads see one version of a file, and others see the disk.
func TestReads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a")
	put := func(text string) {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("${x}1")
	shared, fresh := ModuleScope(dir, ".", new(Reads)), ModuleScope(dir, ".", nil)
	call := func(m map[string]fn, name string, more ...value) string {
		v, err := m[name].Call(append([]value{cty.StringVal("a")}, more...))
		if err != nil {
			return "error"
		}
		return v.AsString()
	}
	vars := func(x string) value { return cty.ObjectVal(map[string]value{"x": cty.StringVal(x)}) }
	if got := call(shared, "file") + call(shared, "templatefile", vars("a")); got != "${x}1a1" {
		t.Fatal(got)
	}
	put("${x}2")
	// The template is kept, but not its result.
	if got := call(shared, "file") + call(shared, "templatefile", vars("b")); got != "${x}1b1" {
		t.Fatal(got)
	}
	if got := call(fresh, "file") + call(fresh, "templatefile", vars("b")); got != "${x}2b2" {
		t.Fatal(got)
	}
	if err := os.Mkdir(filepath.Join(dir, "closed"), 0); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		return
	}
	for name, want := range map[string]typ{"fileexists": boolean, "file": str, "templatefile": dyn, "fileset": cty.Set(str)} {
		args := []value{cty.StringVal("closed/x")}
		if name == "templatefile" {
			args = append(args, cty.EmptyObjectVal)
		} else if name == "fileset" {
			args = []value{cty.StringVal("closed"), cty.StringVal("*")}
		}
		if got, err := shared[name].Call(args); err != nil || got.IsKnown() || got.Type() != want {
			t.Errorf("%s of a file that cannot be read = %#v, %v", name, got, err)
		}
	}
}
