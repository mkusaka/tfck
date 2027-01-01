package analysis

import "testing"

// Another call can pass null, so one call does not prove a fallback useless.
func TestCoalesceInModule(t *testing.T) {
	for source, want := range map[string]bool{
		"variable \"a\" { type = bool }\nlocals { x = coalesce(var.a, true) }":                             false,
		"variable \"a\" { type = bool }\nlocals {\n  y = var.a\n  x = coalesce(local.y, true)\n}":          false,
		"variable \"a\" {\n  type     = bool\n  nullable = false\n}\nlocals { x = coalesce(var.a, true) }": true,
		"variable \"a\" { type = bool }\nlocals { x = coalesce(true, var.a) }":                             true,
		"variable \"a\" { type = bool }\nlocals { x = coalesce(true, false) }":                             true,
	} {
		opt := snapshot(t, "module \"m\" {\n  source = \"./m\"\n  a      = false\n}\n")
		opt.Files["m/main.tf"] = []byte(source + "\n")
		got := false
		for _, d := range check(t, opt).Diagnostics {
			got = got || d.Code == "TFCK_COALESCE"
		}
		if got != want {
			t.Errorf("%s: got %v", source, got)
		}
	}
}
