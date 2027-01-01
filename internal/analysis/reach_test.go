package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func TestReachableValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "schema.json")
	const port = `{"type":"number","optional":true,"description":"Must be between 1 and 65535."}`
	if err := os.WriteFile(path, []byte(`{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"provider":{"block":{}},
		"resource_schemas":{"example_item":{"block":{"attributes":{"port":`+port+`,
			"mode":{"type":"string","optional":true,"description":"Possible values: [\"FAST\", \"SLOW\"]"}},
		"block_types":{"rule":{"nesting_mode":"list","block":{"attributes":{"port":`+port+`}}}}}}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	input := func(name, body string) string { return "variable \"" + name + "\" {\n" + body + "\n}\n" }
	limit := func(expr string) string { return "validation {\ncondition = " + expr + "\nerror_message = \"m\"\n}" }
	item := func(body string) string { return "resource \"example_item\" \"a\" {\n" + body + "\n}\n" }
	flag, env := input("flag", "type = bool"), input("env", "type = string")
	for _, tc := range []struct{ name, source, child, want string }{
		{"arm", flag + item("port = var.flag ? 443 : 70000"), "", "TFCK_VALUE"},
		{"valid arms", flag + item("port = var.flag ? 443 : 80"), "", ""},
		{"null arm", flag + item("port = var.flag ? 443 : null"), "", ""},
		{"local", flag + "locals { port = var.flag ? 0 : 80 }\n" + item("port = local.port"), "", "TFCK_VALUE"},
		{"map entry", env + "locals { modes = { dev = \"FAST\", prod = \"SLWO\" } }\n" + item("mode = local.modes[var.env]"), "", "TFCK_VALUE"},
		{"entry field", env + "locals { all = { dev = { port = 80 }, prod = { port = 0 } } }\n" + item("port = local.all[var.env].port"), "", "TFCK_VALUE"},
		{"other field", env + "locals { all = { dev = { port = 80, size = 0 } } }\n" + item("port = local.all[var.env].port"), "", ""},
		{"lookup default", env + item(`mode = lookup({ dev = "FAST" }, var.env, "none")`), "", "TFCK_VALUE"},
		{"lookup with a known key", item(`mode = lookup({ dev = "FAST" }, "dev", "none")`), "", "TFCK_LOOKUP"},
		{"coalesce", input("mode", "type = string") + item(`mode = coalesce(var.mode, "none")`), "", "TFCK_VALUE"},
		{"default", input("port", "type = number\ndefault = 70000") + item("port = var.port"), "", "TFCK_VALUE"},
		{"object default", input("app", "type = object({ port = number })\ndefault = { port = 0 }") + item("port = var.app.port"), "", "TFCK_VALUE"},
		{"nested block", flag + item("rule {\nport = var.flag ? 443 : 70000\n}"), "", "TFCK_VALUE"},
		{"object validation", input("app", "type = object({ port = number, name = string })\n"+limit("var.app.port >= 1 && var.app.port <= 70000")+"\n"+limit(`var.app.name != ""`)) + item("port = var.app.port"), "", "TFCK_RANGE"},
		{"validation through a local", input("port", "type = number\n"+limit("var.port >= 0 && var.port <= 100")) + "locals { port = var.port }\n" + item("port = local.port"), "", "TFCK_RANGE"},
		{"validation behind a null test", input("port", "type = number\n"+limit("var.port >= 0 && var.port <= 100")) + item("port = var.port == null ? 80 : var.port"), "", "TFCK_RANGE"},
		{"module argument", input("port", "type = number\n"+limit("var.port >= 1 && var.port <= 70000")) + "module \"c\" {\nsource = \"./c\"\nport = var.port\n}\n", input("port", "type = number") + item("port = var.port"), "TFCK_RANGE"},
		{"module validates", input("port", "type = number\n"+limit("var.port >= 1 && var.port <= 70000")) + "module \"c\" {\nsource = \"./c\"\nport = var.port\n}\n", input("port", "type = number\n"+limit("var.port <= 65535")) + item("port = var.port"), ""},
		{"module argument arm", flag + "module \"c\" {\nsource = \"./c\"\nport = var.flag ? 80 : 0\n}\n", input("port", "type = number") + item("port = var.port"), "TFCK_VALUE"},

		// The choice also decides whether the argument exists.
		{"same count", flag + item("count = var.flag ? 1 : 0\nport = var.flag ? 443 : 0"), "", ""},
		{"same count through a local", flag + "locals { on = var.flag }\n" + item("count = local.on ? 1 : 0\nport = var.flag ? 443 : 0"), "", ""},
		{"same dynamic block", flag + item("dynamic \"rule\" {\nfor_each = var.flag ? [1] : []\ncontent {\nport = var.flag ? 443 : 0\n}\n}"), "", ""},
		{"same module count", flag + "module \"c\" {\nsource = \"./c\"\ncount = var.flag ? 1 : 0\nport = var.flag ? 80 : 0\n}\n", input("port", "type = number") + item("port = var.port"), ""},
		{"replaced default", input("port", "type = number\ndefault = 0") + item("port = var.port == 0 ? null : var.port"), "", ""},
		{"iterator in a condition", item("dynamic \"rule\" {\nfor_each = var.ports\ncontent {\nport = rule.value.on ? rule.value.port : null\n}\n}") + input("ports", "type = list(object({ on = bool, port = number }))"), "", ""},
		{"fallback of another type", input("m", "type = map(string)") + item("port = try(var.m[\"b\"], [\"x\"])"), "", "TFCK_VALUE"},
		{"fallback that is no number", input("m", "type = map(object({ p = number }))") + item("port = try(var.m[\"b\"].p, \"none\")"), "", "TFCK_VALUE"},
		{"fallback that converts", input("m", "type = map(object({ p = number }))") + item("port = try(var.m[\"b\"].p, \"80\")"), "", ""},
		{"fallback behind a literal", input("m", "type = map(number)") + item("port = try(var.m[\"b\"], 80, 70000)"), "", "TFCK_TRY"},
		{"first fallback", input("m", "type = map(number)") + item("port = try(var.m[\"b\"], 70000, 80)"), "", "TFCK_VALUE,TFCK_TRY"},
		{"second fallback", input("m", "type = map(number)") + item("port = try(var.m[\"b\"], var.m[\"c\"], 70000)"), "", "TFCK_VALUE"},
		{"arm that a validation rules out", input("flag", "type = bool\nnullable = false\n"+limit("!var.flag")) + item("port = var.flag ? 70000 : 80"), "", ""},
		{"arm that a validation leaves", input("flag", "type = bool\nnullable = false\n"+limit("var.flag")) + item("port = var.flag ? 70000 : 80"), "", "TFCK_VALUE"},
		{"arm for a value that is not permitted", input("env", "type = string\n"+limit(`contains(["a", "b"], var.env)`)) + item(`port = var.env != "a" && var.env != "b" ? 70000 : 80`), "", ""},
		{"arm for two inputs", input("a", "type = bool\nnullable = false") + input("b", "type = bool\nnullable = false") + item("port = var.a && var.b && !var.a ? 70000 : 80"), "", ""},
		{"key that is a star", flag + "locals { all = { \"*\" = { port = 80 }, b = { port = 0 } } }\n" + item("port = local.all[\"*\"].port"), "", ""},
		{"last of equal keys", env + "locals { all = { dev = { port = 0, port = 80 } } }\n" + item("port = local.all[var.env].port"), "", "TFCK_DUPLICATE_KEY"},
		{"list input", input("l", "type = list(string)") + item("port = var.l"), "", "TFCK-V006"},
		{"list input that may be null", input("l", "type = list(string)\ndefault = null") + item("port = var.l"), "", "TFCK-V006"},
		{"untyped input", input("l", "type = any") + item("port = var.l"), "", ""},
		{"list in entries", input("l", "type = list(object({ p = list(string) }))") + item("dynamic \"rule\" {\nfor_each = var.l\ncontent {\nport = rule.value.p\n}\n}"), "", "TFCK-V006"},
		{"unrelated validation", input("port", "type = number\n"+limit("var.port != var.other")) + input("other", "type = number") + item("port = var.port + 1"), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := provider.Load(path, "")
			if err != nil {
				t.Fatal(err)
			}
			opt := snapshot(t, tc.source)
			opt.Provider = reg
			if tc.child != "" {
				opt.Files["c/main.tf"] = []byte(tc.child)
				if err := os.MkdirAll(filepath.Join(opt.Root, "c"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(opt.Root, "c", "main.tf"), []byte(tc.child), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var got []string
			for _, d := range check(t, opt).Diagnostics {
				if d.Severity != "deferred" && d.Code != "TFCK_DEFAULT_NON_NULL" {
					got = append(got, d.Code)
				}
			}
			if strings.Join(got, ",") != tc.want {
				t.Errorf("got %v, want %q", got, tc.want)
			}
		})
	}
}
