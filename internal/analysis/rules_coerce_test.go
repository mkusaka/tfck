package analysis

import (
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// Which written values are implicit conversions, in both profiles. The value
// is the expression on line 5.
func TestImplicitConversionSources(t *testing.T) {
	schema := withFiles(t, Options{Root: t.TempDir()}, map[string]string{"schema.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/sample":{"resource_schemas":{"sample":{"block":{"attributes":{"number":{"type":"number","optional":true},"boolean":{"type":"bool","optional":true},"text":{"type":"string","optional":true},"list":{"type":["list","string"],"optional":true}}}}}}}}`})
	reg, err := provider.Load(schema.Root+"/schema.json", "")
	if err != nil {
		t.Fatal(err)
	}
	const head = "variable \"s\" { type = string }\nvariable \"n\" { type = number }\nvariable \"b\" { type = bool }\nresource \"sample\" \"a\" {\n "
	for _, tc := range []struct {
		argument         string
		standard, strict bool
	}{
		{`number = "1"`, true, true},
		{`number = ("1")`, true, true},
		{`number = var.s`, false, true},
		{`boolean = "${var.s}"`, false, true},
		{`text = "${var.n}"`, false, false},
		{`boolean = "${var.s}e"`, false, true},
		{`number = "${tonumber(var.s)}"`, false, false},
		{`number = core::tonumber("1")`, false, false},
		{`text = true`, false, true},
		{`text = 1.5`, false, true},
		{`text = null`, false, false},
		{`list = []`, false, false},
		{`text = var.b ? 1 : "x"`, false, true},
		{`text = var.b ? "x" : 1`, false, true},
		{`text = var.b ? null : "x"`, false, false},
		{`text = var.b ? [] : []`, false, false},
	} {
		for _, strict := range []bool{false, true} {
			opt := snapshot(t, head+tc.argument+"\n}")
			opt.Provider, opt.Strict = reg, strict
			want := ""
			if strict && tc.strict || !strict && tc.standard {
				want = "TFCK_COERCE 5"
			}
			if got := found(t, opt, "TFCK_COERCE"); got != want {
				t.Errorf("strict=%t %s: got %q, want %q", strict, tc.argument, got, want)
			}
		}
	}
}

// Keys that a type drops are found at every depth of a written value.
func TestLiteralExtrasInCollections(t *testing.T) {
	const object = "object({ a = optional(string) })"
	for _, tc := range []struct{ typ, value, want string }{
		{"map(" + object + ")", "{ k = { x = 1 } }", "TFCK_EXTRA 3"},
		{"list(" + object + ")", "[{ x = 1 }]", "TFCK_EXTRA 3"},
		{"set(" + object + ")", "[{ x = 1 }]", "TFCK_EXTRA 3"},
		{"tuple([string, " + object + "])", "[\"s\", { x = 1 }]", "TFCK_EXTRA 3"},
		{"object({ o = " + object + " })", "{ o = ({ x = 1 }) }", "TFCK_EXTRA 3"},
		{"map(string)", "{ x = \"1\" }", ""},
		{"list(map(string))", "[{ x = \"1\" }]", ""},
		{"any", "[{ x = 1 }]", ""},
		// A value of the wrong shape is an error of its own.
		{"tuple([" + object + "])", "[{}, { x = 1 }]", ""},
		{"list(string)", "{ x = 1 }", ""},
	} {
		opt := snapshot(t, "variable \"v\" {\n type = "+tc.typ+"\n default = "+tc.value+"\n}")
		if got := found(t, opt, "TFCK_EXTRA"); got != tc.want {
			t.Errorf("%s = %s: got %q, want %q", tc.typ, tc.value, got, tc.want)
		}
	}
}
