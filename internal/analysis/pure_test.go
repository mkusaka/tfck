package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Equal text shares a value only if all that it depends on is equal as well, and
// what there is to say about it is said in every root.
func TestPureLocals(t *testing.T) {
	const module = `variable "start" {
  type    = number
  default = 0
}
variable "extra" {
  type    = string
  default = null
}
locals {
  table = jsondecode(file("${path.module}/table.json"))
  at    = local.table.at + var.start
  more  = var.extra == null ? "" : file(var.extra)
  text  = templatestring(local.table.text, { name = "x" })
  tried = try("x", "y")
}
output "at" { value = [1, 2, 3][local.at] }
output "text" { value = { x1 = 1 }[local.text] }
output "more" { value = "${local.more}${local.tried}" }
`
	dir := t.TempDir()
	disk, cache := new(Disk), new(SyntaxCache)
	for _, tc := range []struct{ name, table, call, want string }{
		{"first", `{"at": 1, "text": "${name}1"}`, "", ""},
		{"same", `{"at": 1, "text": "${name}1"}`, "", ""},
		{"other file", `{"at": 5, "text": "${name}1"}`, "", "Invalid index"},
		{"other text", `{"at": 1, "text": "${name}2"}`, "", "Invalid index"},
		{"other input", `{"at": 1, "text": "${name}1"}`, "start = 4", "Invalid index"},
		{"same again", `{"at": 1, "text": "${name}1"}`, "start = 0", ""},
		{"template that calls a file function", `{"at": 1, "text": "${file(\"name.txt\")}"}`, "", "Error in function call"},
	} {
		root := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-"))
		for name, text := range map[string]string{
			"main.tf":      "module \"m\" {\n  source = \"./m\"\n  " + tc.call + "\n}\n",
			"name.txt":     tc.name,
			"m/main.tf":    module,
			"m/table.json": tc.table,
			"m/name.txt":   "x9",
		} {
			path := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, advice := "", 0
		for _, d := range check(t, Options{Root: root, Disk: disk, Cache: cache, Cases: true}).Diagnostics {
			if d.Severity == "error" {
				got = d.Message
			}
			if d.Code == "TFCK_TRY" {
				advice++
			}
		}
		if got != tc.want || advice != 1 {
			t.Errorf("%s: %q with %d warnings about try, want %q with 1", tc.name, got, advice, tc.want)
		}
	}
	shared := 0
	disk.pure.entries.Range(func(_, _ any) bool { shared++; return true })
	if shared == 0 {
		t.Error("nothing was shared")
	}
}
