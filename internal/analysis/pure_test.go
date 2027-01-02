package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zclconf/go-cty/cty"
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

// An unknown value of a resource is shared as well, but only with an equal one.
func TestPureResources(t *testing.T) {
	const module = `variable "at" {
  type = number
}
resource "terraform_data" "row" {
  input = var.at
}
locals {
  row  = [1, 2, 3][terraform_data.row.input]
  name = "${terraform_data.row.id}-${local.words[0]}"
  next = local.name
}
output "all" { value = [local.row, local.next] }
`
	disk := new(Disk)
	shared := func() (all, unknown int) {
		disk.pure.entries.Range(func(_, x any) bool {
			all++
			if e := x.(*pureEntry); e.usable && !e.val.IsWhollyKnown() {
				unknown++
			}
			return true
		})
		return all, unknown
	}
	before := 0
	for _, tc := range []struct{ name, at, words, comment, want string }{
		{"first", "1", "[\"a\"]", "", ""},
		{"same", "1", "[\"a\"]", "", ""},
		{"other value", "5", "[\"a\"]", "", "Invalid index"},
		{"other words", "1", "[]", "", "Invalid index"},
		{"template", "1", "[\"${5}\"]", "", ""},
		{"comment", "1", "[\"a\"]", "# tfck:ignore TFCK_EXPRESSION for later\n", ""},
	} {
		got := ""
		for _, d := range check(t, Options{Root: t.TempDir(), Disk: disk, Files: map[string][]byte{
			"main.tf":         []byte("module \"m\" {\n  source = \"./m\"\n  at     = " + tc.at + "\n}\n"),
			"m/main.tf":       []byte(tc.comment + module),
			"m/words.tf.json": []byte(`{"locals": {"words": ` + tc.words + `}}`),
		}}).Diagnostics {
			if d.Severity == "error" {
				got = d.Message
			}
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		all, unknown := shared()
		if tc.name == "first" && unknown != 2 { // local.name and local.next
			t.Errorf("%d unknown values are shared, want 2", unknown)
		}
		if same := tc.name == "same" || tc.name == "comment"; same != (all == before) {
			t.Errorf("%s: %d values, %d before", tc.name, all, before)
		}
		before = all
	}
}

// Analyses that need a value at the same time wait for the first one.
func TestPureOnce(t *testing.T) {
	disk, costs := new(Disk), &Costs{}
	disk.Costs = costs
	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			r, err := Analyze(t.Context(), Options{Root: t.TempDir(), Disk: disk, Files: map[string][]byte{
				"main.tf": []byte("locals {\n  rows = [for i in range(1000) : upper(\"row ${i}\")]\n  bad = local.rows[1000]\n}\n"),
			}})
			if err != nil || r.Errors != 1 {
				t.Errorf("%+v %v", r.Diagnostics, err)
			}
		})
	}
	wait.Wait()
	usable, others := 0, 0
	disk.pure.entries.Range(func(_, x any) bool {
		if x.(*pureEntry).usable {
			usable++
		} else {
			others++
		}
		return true
	})
	if usable != 1 || others != 1 {
		t.Errorf("%d usable entries and %d others, want 1 and 1", usable, others)
	}
}

func TestSmallType(t *testing.T) {
	object := cty.Object(map[string]cty.Type{"a": cty.String, "b": cty.List(cty.Tuple([]cty.Type{cty.Bool, cty.Number}))})
	for size, want := range map[int]bool{6: true, 5: false, 0: false} {
		if got := smallType(object, &size); got != want {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	size := 1
	if !smallType(cty.NilType, &size) {
		t.Error("no type is small")
	}
}
