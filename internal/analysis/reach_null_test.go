package analysis

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReachingNulls(t *testing.T) {
	const child = `variable "on" {
  type    = bool
  default = true
}
variable "fixed" {
  type     = bool
  default  = true
  nullable = false
}
variable "names" {
  type    = list(string)
  default = []
}
variable "app" {
  type    = object({ port = number })
  default = { port = 1 }
}
resource "terraform_data" "a" { count = var.on ? 1 : 0 }
resource "terraform_data" "b" { count = var.fixed ? 1 : 0 }
resource "terraform_data" "c" { input = join(",", var.names) }
resource "terraform_data" "d" {
  count = var.app == null ? 0 : 1
  input = var.app.port
}
`
	call := func(body string) string { return "module \"m\" {\nsource = \"./c\"\n" + body + "\n}\n" }
	const env = "variable \"env\" { type = string }\n"
	for _, tc := range []struct {
		name, source string
		want         bool
	}{
		{"arm", env + call(`names = var.env == "x" ? ["a"] : null`), true},
		{"optional attribute", "variable \"cfg\" { type = map(object({ on = optional(bool) })) }\n" + call("for_each = var.cfg\non = each.value.on"), true},
		{"fallback", "variable \"cfg\" { type = any }\n" + call("on = try(var.cfg.on, null)"), true},
		{"lookup", "variable \"cfg\" { type = map(bool) }\n" + call(`on = lookup(var.cfg, "on", null)`), true},
		{"through a local", env + "locals { on = var.env == \"x\" ? true : null }\n" + call("on = local.on"), true},

		{"unknown caller", "variable \"on\" { type = bool }\n" + call("on = var.on"), false},
		{"optional attribute with a default", "variable \"cfg\" { type = map(object({ on = optional(bool, true) })) }\n" + call("for_each = var.cfg\non = each.value.on"), false},
		{"not nullable", env + call(`fixed = var.env == "x" ? true : null`), false},
		{"coalesce", env + call(`on = coalesce(var.env == "x" ? true : null, false)`), false},
		{"null decides the count", env + call(`app = var.env == "x" ? { port = 1 } : null`), false},
		{"tested attribute", "variable \"cfg\" { type = object({ n = optional(number) }) }\nlocals {\n  n = try(var.cfg.n, null) != null ? var.cfg.n : 2\n  many = local.n > 1\n}\n", false},
		{"replaced null", env + "locals {\n  a = var.env == \"x\" ? { port = 1 } : null\n  b = local.a != null ? local.a : { port = 2 }\n  c = local.b.port\n}\n", false},
		{"same count", env + "resource \"terraform_data\" \"x\" {\n  count = var.env == \"x\" ? 1 : 0\n  input = local.app.port\n}\nlocals { app = var.env == \"x\" ? { port = 1 } : null }\n", false},
		{"resource fallback", "resource \"terraform_data\" \"x\" { count = 1 }\nlocals {\n  x  = try(terraform_data.x[0], null)\n  id = local.x.id\n}\n", false},
	} {
		opt := snapshot(t, tc.source)
		opt.Files["c/main.tf"] = []byte(child)
		if err := os.MkdirAll(filepath.Join(opt.Root, "c"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(opt.Root, "c", "main.tf"), []byte(child), 0600); err != nil {
			t.Fatal(err)
		}
		got := false
		for _, d := range check(t, opt).Diagnostics {
			got = got || d.Code == "TFCK_NULL_USE"
			if d.Severity == "error" {
				t.Errorf("%s: %s", tc.name, d.Message)
			}
		}
		if got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
