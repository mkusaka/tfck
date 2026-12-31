package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSymbols(t *testing.T) {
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
	call := caller(t, root)
	const size = `docs: How many.
    type: number
    default: 1
    references: modules/app/main.tf:12:15
      live/main.tf:4:3
`
	if got, want := call(0, "-p", "count = $C"), "modules/app/main.tf:12:3 info count = var.size\n  in: aws_security_group.sg\n  var.size modules/app/main.tf:1:11\n    "+size; !strings.HasPrefix(got, want) {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got, want := call(0, "-k", "variable#size"), "modules/app/main.tf:1:11 info var.size\n  "+strings.ReplaceAll(size, "\n    ", "\n  "); !strings.HasPrefix(got, want) {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := call(0, "-k", "variable#size", "--level", "warn"); strings.Contains(got, "info") {
		t.Error(got)
	}
	var found struct {
		Matches []struct {
			File    string
			Symbols []map[string]any
		}
	}
	if err := json.Unmarshal([]byte(call(0, "--format", "json", "-k", "module")), &found); err != nil || len(found.Matches) != 1 || found.Matches[0].File != "live/main.tf" || len(found.Matches[0].Symbols) != 1 || found.Matches[0].Symbols[0]["line"] != 2.0 || found.Matches[0].Symbols[0]["docs"] != "The application." {
		t.Error(found, err)
	}
	if got := call(0, "-k", "aws_security_group > ingress[from_port=22]"); !strings.HasPrefix(got, "modules/app/main.tf:13:3 info aws_security_group.sg.ingress\n") {
		t.Error(got)
	}
	if strings.Contains(call(0, "--level=info"), "hidden_value") {
		t.Error("printed a sensitive default")
	}
	if got := call(0, "-k", ":unused"); !strings.HasPrefix(got, "modules/app/main.tf:6:11 info var.secret\n") || strings.Contains(got, "info var.size") {
		t.Error(got)
	}
	// A reference and an argument of a call lead to the declaration.
	for position, want := range map[string]string{
		"modules/app/main.tf:12:16": "modules/app/main.tf:1:11 info var.size",
		"modules/app/main.tf:12:11": "modules/app/main.tf:1:11 info var.size",
		"live/main.tf:4:3":          "modules/app/main.tf:1:11 info var.size",
		"modules/app/main.tf:15":    "modules/app/main.tf:15:5 info aws_security_group.sg.ingress.content",
	} {
		if got := call(0, position); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %s", position, got)
		}
	}
	// A place limits the search, but not the references.
	if got := call(0, "modules", "-k", "variable#size"); !strings.Contains(got, "live/main.tf:4:3") {
		t.Error(got)
	}
	for _, args := range [][]string{
		{"live", "-k", "variable#size"}, {"live/main.tf:99"}, {"live/main.tf:4:3", "-k", "variable"}, {"-k", "output"}, {"-k", "output["}, {"missing"}, {"missing/**"}, {"-p"},
		{"--rename", "x"}, {"-k", "variable", "--rename", "x"}, {"-k", "#size", "--rename", "secret"}, {"-k", "#size", "--rename", "a", "--delete"}, {"-k", "#size", "-r", "x"},
		{"--dry-run"}, {"--delete"}, {"--unsafe"}, {"--level", "all"}, {"missing", "--move", "x"}, {"--fix", "--format", "sarif", "--dry-run"},
	} {
		call(2, args...)
	}
	if got := call(1, "live/main.tf:4:3", "--rename", "replicas", "--dry-run"); strings.Count(got, "size -> replicas") != 3 {
		t.Error(got)
	}
	call(0, "-k", "#size", "--rename", "replicas")
	call(0, "-p", `resource "aws_security_group" $N { $$$ }`, "--rename", "main")
	call(0, "modules/app", "--move", "modules/web/site")
	for name, want := range map[string]string{
		"live/main.tf":             "source = \"../modules/web/site\"\n  replicas   = 1",
		"modules/web/site/main.tf": "count = var.replicas",
	} {
		if got := fixRead(t, root, name); !strings.Contains(got, want) {
			t.Errorf("%s: %s", name, got)
		}
	}
	if got := fixRead(t, root, "modules/web/site/main.tf"); !strings.HasSuffix(got, "moved {\n  from = aws_security_group.sg\n  to   = aws_security_group.main\n}\n") {
		t.Errorf("%s", got)
	}
}

func caller(t *testing.T, root string) func(int, ...string) string {
	return func(exit int, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if got := runIn(append([]string{root}, args...), &out, &errOut); got != exit {
			t.Fatalf("%v: exit %d, want %d: %s%s", args, got, exit, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}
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
	read := func(name string) string { return fixRead(t, root, name) }
	call := caller(t, root)
	if got := call(0, "-p", "instance_type = $T"); !strings.HasPrefix(got, "app/main.tf:18:3 info instance_type = \"t3.micro\"\n  in: aws_instance.web\n") {
		t.Error(got)
	}
	if got := call(0, "-p", `resource "aws_instance" $N $BODY`); !strings.HasPrefix(got, "app/main.tf:16:26 info aws_instance.web\n") {
		t.Error(got)
	}
	var found struct {
		Matches []struct {
			Range         struct{ Start struct{ Line, Column int } }
			MetaVariables struct {
				Single map[string]struct{ Text string }
			}
		}
	}
	if err := json.Unmarshal([]byte(call(0, "--format=json", "-p", "count = $C")), &found); err != nil || len(found.Matches) != 1 || found.Matches[0].Range.Start.Line != 16 || found.Matches[0].Range.Start.Column != 2 || found.Matches[0].MetaVariables.Single["C"].Text != "var.old" {
		t.Error(found, err)
	}
	// The third argument of the other call would be lost.
	if got := call(0, "-p", "lookup($M, $K)", "-r", "$M[$K]"); !strings.Contains(got, "1 left alone") || !strings.Contains(got, "app/main.tf:13:7") {
		t.Error(got)
	}
	if got := read("app/main.tf"); !strings.Contains(got, `x = var.a["k"]`) || !strings.Contains(got, `y = lookup(var.b, "k", 1)`) {
		t.Error(got)
	}
	call(2, "-p", "count = $C", "-r", "count = = $C")
	call(2, "-p", "variable $N { $$$ }", "--rename", "same")
	call(1, "-p", "variable $N { default = $_ }", "--rename", "app_$N", "--dry-run")
	call(0, "-p", "variable $N { default = $_ }", "--rename", "app_$N")
	if got := read("app/main.tf"); !strings.Contains(got, `variable "app_a"`) || !strings.Contains(got, `x = var.app_a["k"]`) || !strings.Contains(got, "lookup(var.app_b,") {
		t.Error(got)
	}
	if got := call(2, "-p", `variable "old" { $$$ }`, "--delete"); !strings.Contains(got, "app/main.tf:17:23 refers to var.old") || strings.Contains(got, "\n  main.tf") {
		t.Error(got)
	}
	call(0, "-k", "variable#unused", "--delete")
	call(0, "-p", "instance_type = $_", "--delete")
	call(2, "-p", "var.old", "--delete")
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

func TestSelectedFindings(t *testing.T) {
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
	for _, tc := range []struct {
		exit int
		args []string
		want []string // Lines with an error.
	}{
		{1, []string{"live"}, []string{"app/main.tf:7", "app/main.tf:8", "live/main.tf:3", "live/main.tf:5"}},
		{1, []string{"-k", "variable#size"}, []string{"live/main.tf:3"}}, // the argument that a caller gives
		{1, []string{"-k", "variable#names"}, []string{"app/main.tf:7"}}, // a reference
		{1, []string{"-p", "y = $_"}, []string{"app/main.tf:8"}},
		{1, []string{"--pattern", "output $_ $_"}, []string{"live/main.tf:5"}},
		{1, []string{"app/main.tf:7:13"}, []string{"app/main.tf:7"}},
		{1, []string{"live/main.tf:3:3"}, []string{"live/main.tf:3"}},
		{0, []string{"other/main.tf:1:10"}, nil},
		// Of the callers only what concerns the place.
		{1, []string{"app"}, []string{"app/main.tf:7", "app/main.tf:8"}},
		{1, []string{"live/*.tf"}, []string{"live/main.tf:3", "live/main.tf:5"}},
		{1, []string{"**/{app,other}"}, []string{"app/main.tf:7", "app/main.tf:8"}},
		{2, []string{"-k", "variable#other"}, nil},
		{2, []string{"-k", "variable", "-p", "$A"}, nil},
	} {
		var out, errOut bytes.Buffer
		if got := runIn(append([]string{root}, tc.args...), &out, &errOut); got != tc.exit {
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

func TestUnused(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"live/main.tf": `module "app" {
  source  = "../modules/app"
  used    = 1
  ignored = 2
}
module "whole" {
  source = "../modules/whole"
}
output "x" { value = [module.app.used, module.whole] }
`,
		"modules/app/main.tf": `variable "used" { type = number }
variable "ignored" {
  type = number
  validation {
    condition     = var.ignored > 0
    error_message = "Positive."
  }
}
variable "never_set" {
  type    = number
  default = 1
}
locals { dead = 1 }
output "used" { value = var.used + var.never_set }
output "unread" { value = 1 }
output "tested" { value = 1 }
`,
		"modules/app/a.tftest.hcl": "run \"a\" {\n  command = plan\n  variables {\n    used    = 1\n    ignored = 1\n  }\n  assert {\n    condition     = output.tested == 1\n    error_message = \"No.\"\n  }\n}\n",
		"modules/whole/main.tf":    "output \"a\" { value = 1 }\n",
		"modules/orphan/main.tf":   "output \"a\" { value = 1 }\n",
	})
	call := caller(t, root)
	unused := func(level string, args ...string) (out []string) {
		for line := range strings.Lines(call(0, args...)) {
			if place, message, ok := strings.Cut(line, " "+level+" [TFCK_UNUSED] "); ok {
				out = append(out, place+" "+strings.TrimSpace(message))
			}
		}
		return out
	}
	want := []string{
		"modules/app/main.tf:2:1 var.ignored is never used",
		"modules/app/main.tf:9:1 No caller in this repository sets var.never_set, so it always has its default",
		"modules/app/main.tf:13:17 local.dead is never used",
		"modules/app/main.tf:15:1 No caller in this repository reads output.unread",
		"modules/orphan/main.tf:1:1 Nothing in this repository calls this module, unlike others next to it",
	}
	if got := unused("info", "--level", "info"); !slices.Equal(got, want) {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
	if got := call(0); strings.Contains(got, "TFCK_UNUSED") {
		t.Error(got)
	}
	if got := call(0, "-k", ":unused"); strings.Count(got, "info ") != 3+3 || strings.Contains(got, "info var.never_set") {
		t.Error(got)
	}
	fixFixture(t, root, map[string]string{".tfck.hcl": "rules {\n  TFCK_UNUSED = \"warn\"\n}\n"})
	if got := unused("warning", "modules/orphan"); !slices.Equal(got, want[4:]) {
		t.Error(got)
	}
	call(1, "--fail-on", "warn")
}

func TestUnusedThroughModules(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `module "a" {
  source = "./a"
  deep   = 1
  live   = 2
}
`,
		"a/main.tf": `variable "deep" { type = number }
variable "live" { type = number }
locals {
  middle = var.deep
}
module "b" {
  source = "../b"
  deep   = local.middle
  live   = var.live
}
module "remote" {
  source = "example/remote/aws"
  value  = local.sent
}
locals { sent = 1 }
`,
		"b/main.tf": `variable "deep" { type = number }
variable "live" { type = number }
output "live" { value = var.live }
`,
	})
	call := caller(t, root)
	got := call(0, "--level", "info")
	for _, want := range []string{
		"a/main.tf:1:1 info [TFCK_UNUSED] var.deep is never used: it only goes to local.middle, which is not used either",
		"a/main.tf:4:12 info [TFCK_UNUSED] local.middle is never used: it only goes to module.b.deep, which is not used either",
		"b/main.tf:1:1 info [TFCK_UNUSED] var.deep is never used\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "var.live is") || strings.Contains(got, "local.sent is") {
		t.Error(got)
	}
	call(0, "-k", "variable:unused, local:unused", "--delete")
	for name, want := range map[string]string{
		"main.tf":   "module \"a\" {\n  source = \"./a\"\n  live   = 2\n}\n",
		"b/main.tf": "variable \"live\" { type = number }\noutput \"live\" { value = var.live }\n",
	} {
		if got := fixRead(t, root, name); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := fixRead(t, root, "a/main.tf"); strings.Contains(got, "deep") || strings.Contains(got, "middle") || !strings.Contains(got, "live   = var.live") {
		t.Error(got)
	}
	if got := call(0, "--level", "info"); strings.Contains(got, " never used") {
		t.Error(got)
	}
}

func TestComplete(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": "module \"app\" {\n  source = \"./app\"\n  \n}\nresource \"aws_sqs_queue\" \"q\" {\n  name = \"a\"\n  \n}\n",
		"app/main.tf": `variable "size" {
  description = "How many."
  type        = number
}
variable "on" { type = bool }
output "arn" { value = 1 }
`,
	})
	schema, err := filepath.Abs("../../internal/provider/testdata/aws-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	call := caller(t, root)
	for _, tc := range []struct {
		args []string
		want string // The first line.
	}{
		{[]string{"--complete", `resource "aws_sq`}, "aws_sqs_queue"},
		{[]string{"--complete", `resource "aws_sqs_queue" "x" { delay`}, "delay_seconds\tnumber"},
		{[]string{"main.tf:7:3", "--complete", "delay"}, "delay_seconds\tnumber"},
		{[]string{"main.tf:3:3", "--complete", ""}, "on\trequired bool"},
		{[]string{"--complete", `module "x" { source = "./app"
  on = t`}, "true"},
		{[]string{"app", "--complete", "locals { a = [for x in var.s"}, "size\tnullable, required input\tHow many.\tapp/main.tf:1:11"},
		{[]string{"--complete", "locals { a = module.app."}, "arn\tapp/main.tf:6:9"},
		{[]string{"--complete", "locals { a = \"x-${module.app."}, "arn\tapp/main.tf:6:9"},
		{[]string{"--complete", "vari"}, "variable"},
	} {
		got, _, _ := strings.Cut(call(0, append(tc.args, "--schema", schema)...), "\n")
		if got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.args, got, tc.want)
		}
	}
	call(2, "--complete", "zzz")
	call(2, "--complete", "a", "-k", "variable")
	call(2, "--complete", "a", "--fix")
}
