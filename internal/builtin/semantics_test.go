package builtin

import (
	"os"
	"testing"
	"testing/quick"
	"unicode/utf8"

	"github.com/zclconf/go-cty/cty"
)

func TestSamples(t *testing.T) {
	ctx := sampleContext(sampleDir(t))
	for _, sample := range samples {
		t.Run(sample, func(t *testing.T) { evaluateSample(t, ctx, sample) })
	}
}
func TestStaticTypes(t *testing.T) {
	m := Functions("")
	cases := []struct {
		name   string
		input  value
		result typ
	}{
		{"toset", cty.UnknownVal(cty.List(str)), cty.Set(str)},
		{"toset", cty.TupleVal([]value{cty.UnknownVal(str), cty.StringVal("a")}), cty.Set(str)},
		{"tolist", cty.UnknownVal(cty.Set(num)), cty.List(num)},
		{"one", cty.UnknownVal(cty.List(str)), str},
		{"length", cty.DynamicVal, num},
		{"tostring", cty.DynamicVal, str},
	}
	for _, c := range cases {
		got, e := m[c.name].Call([]value{c.input})
		if e != nil || !got.Type().Equals(c.result) {
			t.Errorf("%s: got %#v %v, want %#v", c.name, got, e, c.result)
		}
	}
}
func TestFiles(t *testing.T) {
	dir := t.TempDir()
	if e := os.WriteFile(dir+"/a.txt", []byte("Hello ${name}"), 0600); e != nil {
		t.Fatal(e)
	}
	m := Functions(dir)
	got, e := m["templatefile"].Call([]value{cty.StringVal("a.txt"), cty.ObjectVal(map[string]value{"name": cty.StringVal("world")})})
	if e != nil || !got.RawEquals(cty.StringVal("Hello world")) {
		t.Errorf("render: %#v %v", got, e)
	}
	got, e = m["fileset"].Call([]value{cty.StringVal("."), cty.StringVal("*.txt")})
	if e != nil || !got.RawEquals(cty.SetVal([]value{cty.StringVal("a.txt")})) {
		t.Errorf("glob: %#v %v", got, e)
	}
	for _, s := range []string{"../example", "../a.txt"} {
		got, e = m["file"].Call([]value{cty.StringVal(s)})
		if e != nil || got.IsKnown() {
			t.Error("root escape must yield unknown")
		}
	}
}
func TestSetIdempotent(t *testing.T) {
	f := Functions("")["toset"]
	if e := quick.Check(func(ns []uint8) bool {
		vals := make([]value, len(ns))
		for i, n := range ns {
			vals[i] = cty.NumberIntVal(int64(n))
		}
		x, e := f.Call([]value{cty.TupleVal(vals)})
		if e != nil {
			return false
		}
		y, e := f.Call([]value{x})
		return e == nil && x.RawEquals(y)
	}, nil); e != nil {
		t.Fatal(e)
	}
}
func FuzzBase64RoundTrip(f *testing.F) {
	f.Add("hello")
	f.Add("世界")
	m := Functions("")
	f.Fuzz(func(t *testing.T, s string) {
		if !utf8.ValidString(s) {
			return
		}
		v := cty.StringVal(s)
		b, e := m["base64encode"].Call([]value{v})
		if e != nil {
			t.Fatal(e)
		}
		got, e := m["base64decode"].Call([]value{b})
		if e != nil || !v.RawEquals(got) {
			t.Fatal("round trip failed")
		}
	})
}
func BenchmarkFunctions(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		Functions("")
	}
}
func BenchmarkToSet(b *testing.B) {
	f := Functions("")["toset"]
	args := []value{cty.TupleVal([]value{cty.StringVal("east"), cty.StringVal("west")})}
	b.ReportAllocs()
	for b.Loop() {
		if _, e := f.Call(args); e != nil {
			b.Fatal(e)
		}
	}
}

func TestScope(t *testing.T) {
	m := Scope("")
	if len(m) != 238 {
		t.Fatalf("got %d entries, want 119 canonical and 119 aliases", len(m))
	}
	for name := range Functions("") {
		if f, ok := m["core::"+name]; !ok || f == (fn{}) || f != m[name] {
			t.Errorf("missing or incorrect alias for %s", name)
		}
	}
	delete(m, "length")
	if _, ok := Scope("")["length"]; !ok {
		t.Fatal("mutating a scope affected another module")
	}
}

func TestUnknownAndNull(t *testing.T) {
	m := Functions("")
	tests := []struct {
		name string
		args []value
		want value
	}{
		{"alltrue", []value{cty.ListVal([]value{cty.UnknownVal(boolean), cty.False})}, cty.False},
		{"anytrue", []value{cty.ListVal([]value{cty.UnknownVal(boolean), cty.True})}, cty.True},
		{"ephemeralasnull", []value{cty.StringVal("x").Mark("ephemeral")}, cty.NullVal(str)},
		{"issensitive", []value{cty.UnknownVal(str).Mark("sensitive")}, cty.True},
		{"lookup", []value{cty.ObjectVal(map[string]value{"a": cty.True}), cty.StringVal("a"), cty.UnknownVal(str)}, cty.True},
		{"one", []value{cty.ListValEmpty(num)}, cty.NullVal(num)},
		{"length", []value{cty.UnknownVal(cty.Object(map[string]typ{"a": str}))}, cty.NumberIntVal(1)},
	}
	for _, test := range tests {
		got, e := m[test.name].Call(test.args)
		if e != nil || !got.RawEquals(test.want) {
			t.Errorf("%s got %#v, error %v, want %#v", test.name, got, e, test.want)
		}
	}
}

func TestInvalidArguments(t *testing.T) {
	m := Functions("")
	tests := map[string][]value{
		"cidrhost":    {cty.StringVal("192.0.2.0/24"), cty.NumberIntVal(-257)},
		"cidrsubnet":  {cty.StringVal("192.0.2.0/24"), cty.NumberIntVal(9), cty.Zero},
		"cidrnetmask": {cty.StringVal("2001:db8::/32")},
		"sum":         {cty.EmptyTupleVal},
		"one":         {cty.TupleVal([]value{cty.True, cty.False})},
		"tonumber":    {cty.StringVal("invalid")},
		"coalesce":    {cty.NullVal(str), cty.StringVal("")},
		"lookup":      {cty.EmptyObjectVal, cty.StringVal("missing")},
	}
	for name, args := range tests {
		if _, e := m[name].Call(args); e == nil {
			t.Errorf("%s unexpectedly succeeded", name)
		}
	}
}

func TestRuntimeOnly(t *testing.T) {
	m := Functions("")
	for name, args := range map[string][]value{
		"abspath":       {cty.StringVal("example")},
		"bcrypt":        {cty.StringVal("test")},
		"rsadecrypt":    {cty.StringVal("test"), cty.StringVal("test")},
		"plantimestamp": nil, "timestamp": nil, "uuid": nil,
	} {
		got, e := m[name].Call(args)
		if e != nil || got.IsKnown() || !got.Type().Equals(str) {
			t.Errorf("%s expected deferred string, got %#v %v", name, got, e)
		}
		if name == "rsadecrypt" && !got.HasMark("sensitive") {
			t.Error("deferred plaintext should remain sensitive")
		}
	}
}
