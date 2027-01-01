package analysis

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// Each reported value can arrive at the argument, and nothing else is reported.
func TestOnlyArrivingValuesAreReported(t *testing.T) {
	schema := withFiles(t, Options{Root: t.TempDir()}, map[string]string{"schema.json": `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/example":{"provider":{"block":{}},
		"resource_schemas":{"example_item":{"block":{"attributes":{"port":{"type":"number","optional":true,"description":"Must be between 1 and 65535."},
			"mode":{"type":"string","optional":true,"description":"Possible values: [\"FAST\", \"SLOW\"]"}}}}}}}}`})
	input := func(name, body string) string { return "variable \"" + name + "\" {\n" + body + "\n}\n" }
	limit := func(expr string) string { return "validation {\ncondition = " + expr + "\nerror_message = \"m\"\n}" }
	item := func(body string) string { return "resource \"example_item\" \"a\" {\n" + body + "\n}\n" }
	call := func(body string) string { return "module \"c\" {\nsource = \"./c\"\n" + body + "\n}\n" }
	flag, env, i := input("flag", "type = bool"), input("env", "type = string"), input("i", "type = number")
	maps := input("m", "type = map(number)")
	child := input("port", "type = number") + item("port = var.port")
	for _, tc := range []struct{ name, source, child, want string }{
		{"arm that a constant excludes", i + "locals {\n off = false\n port = local.off ? 0 : var.i\n }\n" + item("port = local.port"), "", ""},
		{"arm that a constant selects", i + "locals {\n off = false\n port = local.off ? var.i : 0\n }\n" + item("port = local.port"), "", "TFCK-V012"},
		{"element of a written list", i + item("port = [80, 0][var.i]"), "", "TFCK_VALUE"},
		{"valid elements", i + item("port = [80, 443][var.i]"), "", ""},
		{"unary", flag + item("port = var.flag ? 80 : -1"), "", "TFCK_VALUE"},
		{"object in an arm", flag + item("port = var.flag ? 80 : {}"), "", "TFCK_EXPRESSION,TFCK_VALUE"},
		{"list in an arm", flag + item("port = var.flag ? 80 : []"), "", "TFCK_EXPRESSION,TFCK_VALUE"},
		{"template with a name", env + item("mode = var.env == \"\" ? \"FAST\" : \"S-${var.env}\""), "", ""},
		{"traversal of an element", env + "locals { all = { a = { p = 0 } } }\n" + item("port = local.all[var.env].p"), "", "TFCK_VALUE"},
		{"key that decides the count", env + item("count = var.env == \"\" ? 0 : 1\nport = { a = 0 }[var.env]"), "", ""},
		{"lookup without a default", env + item("port = lookup({ a = 0 }, var.env)"), "", "TFCK_VALUE"},
		{"lookup default of an unknown map", maps + env + item("port = lookup(var.m, var.env, 0)"), "", "TFCK_VALUE"},
		{"lookup default behind the count", maps + item("count = length(var.m)\nport = lookup(var.m, \"a\", 0)"), "", ""},
		{"try", maps + item("port = try(var.m[\"a\"], 0)"), "", "TFCK_VALUE"},
		{"try around a resource", flag + "resource \"example_item\" \"b\" { count = var.flag ? 1 : 0 }\n" + item("port = try(example_item.b[0].port, 0)"), "", ""},
		{"null first argument of coalesce", flag + item("mode = coalesce(var.flag ? null : \"FAST\", \"SLOW\")"), "", ""},
		{"default behind a null test", input("port", "type = number\ndefault = 0") + item("port = var.port != null ? var.port : 80"), "", "TFCK_VALUE"},
		{"default that the condition excludes", input("port", "type = number\ndefault = 0") + item("port = var.port != 0 ? var.port : 80"), "", ""},
		{"default behind another condition", flag + input("port", "type = number\ndefault = 0") + item("port = var.flag ? var.port : 80"), "", "TFCK_VALUE"},
		{"module default arm", flag + call("port = var.flag ? 80 : 0"), child, "TFCK_VALUE"},
		{"argument of a module", i + call("port = var.i"), input("port", "type = number\ndefault = 0") + item("port = var.port"), ""},
		{"enum validation", input("mode", "type = string\n"+limit("contains([\"FAST\", \"SLWO\"], var.mode)")) + "locals { mode = var.mode }\n" + item("mode = local.mode"), "", "TFCK_ENUM"},
		{"validation of another type", input("port", "type = string\n"+limit("contains([\"0\"], var.port)")) + "locals { p = var.port }\n" + item("port = local.p"), "", ""},
		{"untyped validation", input("port", limit("var.port >= 0")) + "locals { p = var.port }\n" + item("port = local.p"), "", "TFCK_UNTYPED"},
		{"empty range", input("port", "type = number\n"+limit("var.port > 70000")+"\n"+limit("var.port < 0")) + "locals { p = var.port }\n" + item("port = local.p"), "", ""},
		{"map field validation", input("m", "type = map(number)\n"+limit("var.m.a >= 0")) + "locals { p = var.m.a }\n" + item("port = local.p"), "", "TFCK_RANGE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := provider.Load(schema.Root+"/schema.json", "")
			if err != nil {
				t.Fatal(err)
			}
			opt := snapshot(t, tc.source)
			opt.Provider = reg
			if tc.child != "" {
				opt = withFiles(t, opt, map[string]string{"c/main.tf": tc.child})
			}
			var got []string
			for _, d := range check(t, opt).Diagnostics {
				if d.Severity != "deferred" && d.Code != "TFCK_DEFAULT_NON_NULL" {
					got = append(got, d.Code)
				}
			}
			if strings.Join(got, ",") != tc.want {
				t.Errorf("got %v, want %q: %+v", got, tc.want, check(t, opt).Diagnostics)
			}
		})
	}
}

// A null that a caller in view can pass to an operation that fails on it.
func TestOnlyReachableNullsAreReported(t *testing.T) {
	const child = `variable "l" {
  type = list(string)
  %s
}
locals { n = length(var.l) }`
	const flag = "variable \"flag\" { type = bool }\n"
	call := func(body string) string { return "module \"c\" {\n source = \"./c\"\n " + body + "\n}" }
	items := func(attr string) string {
		return "variable \"m\" {\n type = map(object({ l = " + attr + " }))\n}\nlocals { all = var.m }\n"
	}
	object := func(attr string) string {
		return "variable \"o\" {\n type = object({ l = " + attr + " })\n}\n"
	}
	for _, tc := range []struct {
		name, root, input string
		want              bool
	}{
		{"null arm", flag + call("l = var.flag ? null : []"), "", true},
		{"no null", flag + call("l = var.flag ? [\"a\"] : []"), "", false},
		{"replaced by the default", flag + call("l = var.flag ? null : []"), "nullable = false\n default = []", false},
		{"optional attribute", object("optional(list(string))") + call("l = var.o.l"), "", true},
		{"optional attribute with a default", object("optional(list(string), [])") + call("l = var.o.l"), "", false},
		{"required attribute", object("list(string)") + call("l = var.o.l"), "", false},
		{"optional attribute of each value", items("optional(list(string))") + call("for_each = local.all\n l = each.value.l"), "", true},
		{"required attribute of each value", items("list(string)") + call("for_each = var.m\n l = each.value.l"), "", false},
		{"coalesce drops null", flag + call("l = coalesce(var.flag ? null : [], [\"a\"])"), "", false},
		{"left out", call(""), "default = null", false},
	} {
		opt := withFiles(t, snapshot(t, tc.root), map[string]string{"c/main.tf": fmt.Sprintf(child, tc.input)})
		got := false
		for _, d := range check(t, opt).Diagnostics {
			if d.Code == "TFCK_NULL_USE" {
				got = true
				if d.Certainty != "possible" {
					t.Error(tc.name, d)
				}
			}
		}
		if got != tc.want {
			t.Errorf("%s: got %t, %+v", tc.name, got, check(t, opt).Diagnostics)
		}
	}
}
