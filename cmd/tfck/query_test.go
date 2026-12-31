package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestQueryAndRename(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"live/main.tf": "# The application.\nmodule \"app\" {\n  source = \"../modules/app\"\n  size   = 1\n}\n",
		"modules/app/main.tf": `variable "size" {
  description = "How many."
  type        = number
  default     = 1
}
variable "secret" {
  type      = string
  sensitive = true
  default   = "hidden_value"
}
resource "aws_security_group" "sg" {
  count = var.size
  dynamic "ingress" {
    for_each = [1]
    content { from_port = 22 }
  }
}
`,
	})
	call := func(exit int, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if got := run(args, &out, &errOut); got != exit {
			t.Fatalf("%v: exit %d, want %d: %s%s", args, got, exit, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}
	if got, want := call(0, "query", "-p", "count = $C", root, "--info"), `modules/app/main.tf:12:3 count = var.size
  in aws_security_group.sg
  var.size modules/app/main.tf:1:11
    docs: How many.
    type: number
    default: 1
    references: live/main.tf:4:3
      modules/app/main.tf:12:15
`; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	var found []struct {
		File    string
		Symbols []map[string]any
	}
	if err := json.Unmarshal([]byte(call(0, "query", "--json", "--info", "-k", "module", root)), &found); err != nil || len(found) != 1 || found[0].File != "live/main.tf" || len(found[0].Symbols) != 1 || found[0].Symbols[0]["line"] != 2.0 || found[0].Symbols[0]["docs"] != "The application." {
		t.Error(found, err)
	}
	if got := call(0, "query", "-k", "aws_security_group > ingress[from_port=22]", root); got != "modules/app/main.tf:13:3 dynamic \"ingress\" { ...\n" {
		t.Error(got)
	}
	if strings.Contains(call(0, "query", "-k", "variable", "--info", root), "hidden_value") {
		t.Error("printed a sensitive default")
	}
	if got := call(0, "query", "-k", "*:unused", root); !strings.Contains(got, `"secret"`) || strings.Contains(got, `"size"`) {
		t.Error(got)
	}
	// Arguments and outputs of a call lead into the module.
	if got := call(0, "query", "-p", "size = $_", "--info", root); !strings.Contains(got, "\n  var.size modules/app/main.tf:1:11\n") {
		t.Error(got)
	}
	for position, want := range map[string]string{
		"modules/app/main.tf:12:16": "modules/app/main.tf:1:1 variable \"size\"", // a reference
		"modules/app/main.tf:12:11": "modules/app/main.tf:1:1 variable \"size\"",
		"live/main.tf:4:3":          "modules/app/main.tf:1:1 variable \"size\"", // an argument of the call
		"modules/app/main.tf:15":    "modules/app/main.tf:15:5 content",
	} {
		if got := call(0, "query", filepath.Join(root, position), root); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %s", position, got)
		}
	}
	call(1, "query", filepath.Join(root, "live/main.tf:99"), root)
	call(2, "query", filepath.Join(root, "live/main.tf:4:3"), "-k", "variable", root)
	call(1, "rename", filepath.Join(root, "live/main.tf:4:3"), "-r", "replicas", root)
	call(1, "query", "-k", "output", root)
	call(2, "query", "-k", "output[", root)
	call(2, "rename", "-k", "variable", "-r", "x", root)
	call(2, "rename", "-k", "#size", "-r", "secret", root)
	call(1, "rename", "-k", "#size", "-r", "replicas", root)
	call(0, "rename", "-k", "#size", "-r", "replicas", root, "-U")
	call(0, "rename", "-p", `resource "aws_security_group" $N { $$$ }`, "-r", "main", root, "-U")
	call(0, "move", filepath.Join(root, "modules/app"), filepath.Join(root, "modules/web/site"), root, "-U")
	for name, want := range map[string]string{
		"live/main.tf":             "source = \"../modules/web/site\"\n  replicas   = 1",
		"modules/web/site/main.tf": "count = var.replicas",
	} {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s: %s %v", name, b, err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(root, "modules/web/site/main.tf"))
	if !strings.HasSuffix(string(b), "moved {\n  from = aws_security_group.sg\n  to   = aws_security_group.main\n}\n") {
		t.Errorf("%s", b)
	}
	call(2, "move", filepath.Join(root, "missing"), filepath.Join(root, "x"), root)
}

func TestPatternChanges(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `# A license.

module "app" {
  source = "./app"
  old    = 1
}
`,
		"app/main.tf": `variable "old" { type = number }

# Nobody needs it.
variable "unused" {
  type = string
}

variable "a" { default = 1 }
variable "b" { default = 1 }

locals {
  x = lookup(var.a, "k")
  y = lookup(var.b, "k", 1)
}

resource "aws_instance" "web" {
  count         = var.old
  instance_type = "t3.micro" # Small.
}
`,
	})
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	call := func(exit int, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if got := run(append(args, root), &out, &errOut); got != exit {
			t.Fatalf("%v: exit %d, want %d: %s%s", args, got, exit, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}
	if got := call(0, "query", "-p", "instance_type = $T"); got != "app/main.tf:18:3 instance_type = \"t3.micro\"\n" {
		t.Error(got)
	}
	if got := call(0, "query", "-p", `resource "aws_instance" $N $BODY`); !strings.HasPrefix(got, "app/main.tf:16:1 resource \"aws_instance\" \"web\" { ...\n") {
		t.Error(got)
	}
	var found []struct {
		Range         struct{ Start struct{ Line, Column int } }
		MetaVariables struct {
			Single map[string]struct{ Text string }
		}
	}
	if err := json.Unmarshal([]byte(call(0, "query", "--json=compact", "-p", "count = $C")), &found); err != nil || len(found) != 1 || found[0].Range.Start.Line != 16 || found[0].Range.Start.Column != 2 || found[0].MetaVariables.Single["C"].Text != "var.old" {
		t.Error(found, err)
	}
	// The third argument of the other call would be lost.
	if got := call(0, "query", "-p", "lookup($M, $K)", "-r", "$M[$K]", "-U"); !strings.Contains(got, "1 left alone") || !strings.Contains(got, "app/main.tf:13:7") {
		t.Error(got)
	}
	if got := read("app/main.tf"); !strings.Contains(got, `x = var.a["k"]`) || !strings.Contains(got, `y = lookup(var.b, "k", 1)`) {
		t.Error(got)
	}
	call(2, "query", "-p", "count = $C", "-r", "count = = $C", "-U")
	call(2, "query", "-k", "variable", "-r", "x")
	call(2, "query", "variable")
	call(2, "query", "-p")
	call(2, "rename", "-p", "variable $N { $$$ }", "-r", "same")
	call(1, "rename", "-p", "variable $N { default = $_ }", "-r", "app_$N")
	call(0, "rename", "-p", "variable $N { default = $_ }", "-r", "app_$N", "-U")
	if got := read("app/main.tf"); !strings.Contains(got, `variable "app_a"`) || !strings.Contains(got, `x = var.app_a["k"]`) || !strings.Contains(got, "lookup(var.app_b,") {
		t.Error(got)
	}
	if got := call(2, "delete", "-p", `variable "old" { $$$ }`, "-U"); !strings.Contains(got, "app/main.tf:17:23 refers to var.old") || !strings.Contains(got, "main.tf:5:3 refers to var.old") {
		t.Error(got)
	}
	call(0, "delete", "-k", "variable#unused", "-U")
	call(0, "delete", "-p", "instance_type = $_", "-U")
	call(2, "delete", "-p", "var.old", "-U")
	if got, want := read("app/main.tf"), `variable "old" { type = number }

variable "app_a" { default = 1 }
variable "app_b" { default = 1 }

locals {
  x = var.app_a["k"]
  y = lookup(var.app_b, "k", 1)
}

resource "aws_instance" "web" {
  count         = var.old
}
`; got != want {
		t.Errorf("got\n%s", got)
	}
}

func TestDiagnoseSelection(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"live/main.tf": `module "app" {
  source = "../app"
  size   = "many"
}
output "a" { value = var.missing }
`,
		"other/main.tf": "variable \"far\" {}\n",
		"app/main.tf": `variable "size" { type = number }
variable "names" {
  type    = list(string)
  default = []
}
locals {
  x = var.names + 1
  y = local.nowhere
}
`,
	})
	live := filepath.Join(root, "live")
	for _, tc := range []struct {
		exit int
		args []string
		want []string // Lines with an error.
	}{
		{1, nil, []string{"../app/main.tf:7", "../app/main.tf:8", "main.tf:3", "main.tf:5"}},
		{1, []string{"-k", "variable#size"}, []string{"main.tf:3"}},         // the argument that a caller gives
		{1, []string{"-k", "variable#names"}, []string{"../app/main.tf:7"}}, // a reference
		{1, []string{"-p", "y = $_"}, []string{"../app/main.tf:8"}},
		{1, []string{"--pattern", "output $_ $_"}, []string{"main.tf:5"}},
		{1, []string{filepath.Join(root, "app/main.tf:7:13")}, []string{"../app/main.tf:7"}},
		{1, []string{filepath.Join(root, "live/main.tf:3:3")}, []string{"main.tf:3"}},
		{2, []string{filepath.Join(root, "other/main.tf:1:10")}, nil},
		{2, []string{"-k", "variable#other"}, nil},
		{2, []string{"-k", "variable", "-p", "$A"}, nil},
	} {
		var out, errOut bytes.Buffer
		if got := run(append([]string{"diagnose", live}, tc.args...), &out, &errOut); got != tc.exit {
			t.Errorf("%v: exit %d: %s%s", tc.args, got, &out, &errOut)
		}
		var got []string
		for line := range strings.Lines(out.String()) {
			if place, _, ok := strings.Cut(line, " error "); ok {
				got = append(got, place[:strings.LastIndexByte(place, ':')])
			}
		}
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, tc.want) {
			t.Errorf("%v: got %q, want %q\n%s", tc.args, got, tc.want, &out)
		}
	}
}
