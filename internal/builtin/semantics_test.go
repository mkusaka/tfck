package builtin

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	for _, s := range []string{"../example", "../a.txt", "~/.ssh/id_rsa.pub"} {
		got, e = m["file"].Call([]value{cty.StringVal(s)})
		if e != nil || got.IsKnown() {
			t.Errorf("%s must yield unknown", s)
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

func TestRuntimeOnly(t *testing.T) { checkRuntimeOnly(t) }

func checkRuntimeOnly(t *testing.T) {
	t.Helper()
	m := Functions("")
	for name, args := range map[string][]value{
		"abspath":       {cty.StringVal("example")},
		"bcrypt":        {cty.StringVal("test")},
		"rsadecrypt":    {cty.StringVal("dGVzdA=="), cty.UnknownVal(str)},
		"plantimestamp": nil, "timestamp": nil, "uuid": nil,
	} {
		got, e := m[name].Call(args)
		if e != nil || got.IsKnown() || !got.Type().Equals(str) {
			t.Errorf("%s expected deferred string, got %#v %v", name, got, e)
		}
		plain, _ := got.Unmark()
		if !plain.Range().DefinitelyNotNull() {
			t.Errorf("%s result may be null", name)
		}
		if name == "rsadecrypt" && !got.HasMark("sensitive") {
			t.Error("deferred plaintext should remain sensitive")
		}
	}
}

func TestRuntimeArguments(t *testing.T) {
	m := Functions("")
	dir := t.TempDir()
	input := dir + string(filepath.Separator) + "child" + string(filepath.Separator) + ".."
	got, err := m["abspath"].Call([]value{cty.StringVal(input)})
	if err != nil || !got.RawEquals(cty.StringVal(filepath.ToSlash(dir))) {
		t.Error("explicit absolute path should be cleaned without reading the working directory")
	}
	for _, args := range [][]value{
		{cty.UnknownVal(str), cty.NumberIntVal(32)},
		{cty.StringVal(strings.Repeat("é", 37)), cty.UnknownVal(num)},
	} {
		if _, err := m["bcrypt"].Call(args); err == nil {
			t.Error("expected known invalid bcrypt argument")
		}
	}
	if _, err := m["rsadecrypt"].Call([]value{cty.StringVal("!"), cty.UnknownVal(str)}); err == nil {
		t.Error("malformed base64 accepted")
	}
}

func TestGzipWire(t *testing.T) {
	f := Functions("")["base64gzip"]
	// Terraform 1.15.0 console outputs. Keep these checks active offline.
	for input, want := range map[string]string{
		"":      "H4sIAAAAAAAA/wAAAP//AQAA//8AAAAAAAAAAA==",
		"hello": "H4sIAAAAAAAA/8pIzcnJBwAAAP//AQAA//+GphA2BQAAAA==",
		"こんにちは": "H4sIAAAAAAAA/3rcOPlx0+THjasfNy583LgeAAAA//8BAAD//+cbhLgPAAAA",
	} {
		got, err := f.Call([]value{cty.StringVal(input)})
		if err != nil || !got.RawEquals(cty.StringVal(want)) {
			t.Errorf("gzip wire mismatch for %q", input)
		}
	}
}

func TestGzipRoundTrip(t *testing.T) {
	f := Functions("")["base64gzip"]
	if err := quick.Check(func(input string) bool {
		v := cty.StringVal(input)
		got, err := f.Call([]value{v})
		if err != nil {
			return false
		}
		data, err := b64.Strict().DecodeString(got.AsString())
		if err != nil {
			return false
		}
		reader, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return false
		}
		defer reader.Close()
		text := v.AsString()
		decoded, err := io.ReadAll(io.LimitReader(reader, int64(len(text))+1))
		return err == nil && string(decoded) == text
	}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateResultAndFileBoundary(t *testing.T) {
	scope := Scope(sampleDir(t))
	obj := cty.ObjectVal(map[string]value{"n": cty.NumberIntVal(3)})
	vars := cty.ObjectVal(map[string]value{"name": obj})
	got, err := scope["core::templatefile"].Call([]value{cty.StringVal("only.tftpl"), vars})
	if err != nil || !got.RawEquals(obj) {
		t.Fatal("lost single-interpolation object type")
	}
	for _, tc := range []struct {
		name string
		args []value
	}{
		{"templatestring", []value{cty.StringVal("${name}"), vars}},
		{"templatestring", []value{cty.StringVal(`${core::file("input.txt")}`), vars}},
		{"fileexists", []value{cty.StringVal(".")}},
		{"file", []value{cty.StringVal("raw.bin")}},
	} {
		if _, err := scope[tc.name].Call(tc.args); err == nil {
			t.Errorf("expected %s argument error", tc.name)
		}
	}
	for _, dir := range []string{"absent", "input.txt"} {
		got, err := scope["fileset"].Call([]value{cty.StringVal(dir), cty.StringVal("*")})
		if err != nil || !got.RawEquals(cty.SetValEmpty(str)) {
			t.Error("expected typed empty file set")
		}
	}
	for _, name := range []string{"fileexists", "file", "filebase64"} {
		got, err := scope[name].Call([]value{cty.StringVal("../outside")})
		if err != nil || got.IsKnown() {
			t.Errorf("%s should defer outside the configured root", name)
		}
	}
}

// Keep Terraform's observable edge behavior covered even without an oracle.
func TestCIDRCompatibility(t *testing.T) {
	scope := Functions("")
	cases := []struct {
		name, prefix, want string
		numbers            []int64
	}{
		{"cidrhost", "010.001.002.003/024", "10.1.2.1", []int64{1}},
		{"cidrhost", "08000::/1", "8000::1", []int64{1}},
		{"cidrhost", "00::00ab1:0/112", "::ab1:2", []int64{2}},
		{"cidrhost", "::ffff:010.0.0.0/104", "0:1::ffff:a00:0", []int64{1}},
		{"cidrhost", "::ffff:192.0.2.1/120", "0:1::ffff:c000:200", []int64{1}},
		{"cidrsubnet", "10.0.1.192/26", "0.0.0.48/28", []int64{2, -3}},
		{"cidrsubnet", "::ffff:192.0.2.1/120", "192.0.2.64/26", []int64{2, 1}},
		{"cidrnetmask", "001.2.3.4/016", "255.255.0.0", nil},
	}
	for _, tc := range cases {
		args := []value{cty.StringVal(tc.prefix)}
		for _, n := range tc.numbers {
			args = append(args, cty.NumberIntVal(n))
		}
		got, err := scope[tc.name].Call(args)
		if err != nil || !got.RawEquals(cty.StringVal(tc.want)) {
			t.Errorf("%s(%q) mismatch", tc.name, tc.prefix)
		}
	}
}
