package analysis

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
)

func FuzzRest2InstalledManifest(f *testing.F) {
	f.Add(`{"Modules":[{"Key":"m","Source":"acme/example/test","Version":"1.2.3","Dir":"module"}]}`)
	f.Add(`{"Modules":[{"Key":"m","Dir":"../elsewhere"}]}`)
	f.Add(`{"Modules":[{"Key":2}]}`)
	f.Add(`{"Modules":null}`)
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 768 {
			return
		}
		var decoded struct{ Modules []installedModule }
		if err := json.Unmarshal([]byte(src), &decoded); err != nil {
			decoded.Modules = nil
		}
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(installedModules)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(installedModules+"modules.json")), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		m := rest2Module(t, Options{Root: root})
		if got := m.Disk.installed(root); !slices.Equal(got, decoded.Modules) {
			t.Fatalf("manifest entries %+v, want %+v", got, decoded.Modules)
		}
	})
}

func FuzzRest2LegacyEdit(f *testing.F) {
	f.Add(uint16(0), false, false)
	f.Add(uint16(42), true, false)
	f.Add(uint16(17), false, true)
	f.Fuzz(func(t *testing.T, n uint16, relative, modern bool) {
		m := rest2Module(t, Options{})
		const name = "main.tf"
		number := strconv.Itoa(int(n))
		prefix, suffix := "."+number, "["+number+"]"
		if modern {
			prefix = suffix
		}
		base := "local.lst"
		if relative {
			base = "(local.lst)"
		}
		source := fmt.Sprintf("locals { a = %s%s }", base, prefix)
		m.sources[name] = []byte(source)
		m.checkLegacySyntax()
		got := rest2Diagnostics(m, "TFCK_LEGACY")
		if modern {
			if len(got) > 0 {
				t.Fatalf("modern index has a legacy edit: %+v", got)
			}
			return
		}
		if len(got) != 1 || got[0].Suggestion != suffix || got[0].Range.File != name {
			t.Fatalf("missing legacy edit: %+v", got)
		}
		r := got[0].Range
		start, end := r.Column-1, r.EndColumn-1
		if start < 0 || end < start || end > len(source) || source[:start]+got[0].Suggestion+source[end:] != strings.Replace(source, prefix+" }", suffix+" }", 1) {
			t.Fatalf("suggestion applied at the wrong source span: %+v", got[0])
		}
	})
}

func TestRest2OriginsMatchProjection(t *testing.T) {
	for i := range 12 {
		m := rest2Module(t, Options{})
		key, selected := fmt.Sprintf("k%d", i), fmt.Sprintf("f%d", i)
		const other = "untouched"
		inputText := fmt.Sprintf(`{ %s = { actual = "expected", another = "%s" }, z = { actual = "wrong", another = "wrong" } }`, key, other)
		in := valuesExpr(t, inputText)
		m.inputs = map[string]input{"m": {expr: in}}
		forExpr := fmt.Sprintf(`{for k,v in var.m : k => { another = v.another, %s = v.actual } if k != "z"}`, selected)
		src := valuesExpr(t, forExpr)
		val, ds := in.Value(nil)
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		projected, ds := src.Value(&hcl.EvalContext{Variables: bindings{"var": cty.ObjectVal(map[string]cty.Value{"m": val})}})
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		instance := projected.GetAttr(key)
		m.current = &decl{block: &hcl.Block{Body: rest2Body(t, "each.tf", "for_each = "+forExpr)}}
		each := cty.ObjectVal(map[string]cty.Value{"key": cty.StringVal(key), "value": instance})
		e := valuesExpr(t, "each.value."+selected)
		want, ds := e.Value(&hcl.EvalContext{Variables: bindings{"each": each}})
		if ds.HasErrors() {
			t.Fatal(ds)
		}
		r, _, ok := m.origin(e, bindings{"each": each})
		if !ok || !r.CanSliceBytes([]byte(inputText)) {
			t.Fatalf("key %s origin: %v, %t", key, r, ok)
		}
		got, ds := valuesExpr(t, string(r.SliceBytes([]byte(inputText)))).Value(nil)
		if ds.HasErrors() || !got.RawEquals(want) {
			t.Errorf("key %s: traced %v, evaluated %v", key, got, want)
		}
	}
}
