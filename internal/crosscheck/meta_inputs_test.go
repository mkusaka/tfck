package crosscheck

import (
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type metaTree map[string]string

type metaInput struct {
	head, base metaTree
	repository bool
}

func metaPick[T any](r *rand.Rand, xs ...T) T { return xs[r.IntN(len(xs))] }

// Each family supplies a small dependency graph, not an expected diagnostic.
// Vary the shape of expressions, the surrounding declarations and the options independently.
func metaGenerate(seed uint64) metaInput {
	r := rand.New(rand.NewPCG(seed, 0x7466636b))
	head := metaTree{}
	in := metaInput{head: head}
	var blocks []string
	out := func(expr string) {
		blocks = append(blocks, fmt.Sprintf("output %q {\n  value = %s\n}\n", fmt.Sprintf("value%d", len(blocks)), expr))
	}
	switch seed % 13 {
	case 0: // Symbolic values and refinement, with and without a concrete witness.
		typ := metaPick(r, "number", "string", "bool", "list(string)", "object({ port = optional(number) })")
		blocks = append(blocks, fmt.Sprintf("variable \"item\" { type = %s }\n", typ))
		for _, expr := range map[string][]string{
			"number":                              {"var.item + 1", "var.item == null ? 0 : var.item", "tostring(var.item)", "var.item == \"1\""},
			"string":                              {"upper(var.item)", `"a${var.item}"`, `coalesce(var.item, "")`, "length(var.item)"},
			"bool":                                {"!var.item", `var.item ? 1 : "a"`, `var.item && true`, "var.item ? [1][1] : 0"},
			"list(string)":                        {"[for v in var.item : upper(v)]", "var.item == []", "concat(var.item, [])", "var.item[0]"},
			"object({ port = optional(number) })": {"var.item.port + 1", "try(var.item.prot, null)", "var.item == null ? 0 : var.item.port", `lookup(var.item, "port", 0)`},
		}[typ] {
			out(expr)
		}
		if r.IntN(2) == 0 {
			head[metaPick(r, "env.tfvars", "terraform.tfvars", "env/one.tfvars")] = "item = null\n"
		}
	case 1: // Resource references in and around language scopes.
		blocks = append(blocks, "resource \"terraform_data\" \"pool\" { for_each = { one = 1 } }\n")
		binder := metaPick(r, "entry", "resource", "item")
		collection := metaPick(r, "terraform_data.pool", "[terraform_data.pool[\"one\"], terraform_data.pool[\"one\"]]", "values(terraform_data.pool)")
		out(fmt.Sprintf("[for %s in %s : %s.%s]", binder, collection, binder, metaPick(r, "output", "id", "unknown")))
		out(metaPick(r, `terraform_data.pool.id`, `terraform_data.pool["one"].input`, `try(terraform_data.pool["missing"].id, null)`))
	case 2: // Linked roots and output reads in different expression positions.
		in.repository = true
		kind, field := "s3", "key"
		if r.IntN(2) == 0 {
			kind, field = "gcs", "prefix"
		}
		bucket := fmt.Sprintf("state%d", r.IntN(3))
		head["writer/main.tf"] = fmt.Sprintf("terraform {\n  backend %q {\n    bucket = %q\n    %s = \"test\"\n  }\n}\noutput \"item\" { value = 1 }\n", kind, bucket, field)
		ref := "data.terraform_remote_state.shared.outputs." + metaPick(r, "item", "missing", "items")
		blocks = append(blocks, fmt.Sprintf("data \"terraform_remote_state\" \"shared\" {\n  backend = %q\n  config = {bucket = %q, %s = \"test\"}\n}\n", kind, bucket, field))
		for _, expr := range []string{ref, "[" + ref + "]"} {
			if r.IntN(2) == 0 {
				out(expr)
			} else {
				blocks = append(blocks, fmt.Sprintf("locals { read%d = %s }\n", len(blocks), expr))
			}
		}
	case 3: // Tests with both forward and backward references, and symbolic runs.
		blocks = append(blocks, "variable \"item\" { default = 1 }\n", "output \"answer\" { value = var.item }\n")
		a, b := "first", "second"
		if r.IntN(2) == 0 {
			a, b = b, a
		}
		head[metaPick(r, "checks.tftest.hcl", "tests/checks.tftest.hcl")] = fmt.Sprintf(`variables { item = 4 }
run %q {
  assert {
    condition = run.first.answer == 4
    error_message = "wrong answer"
  }
}
run %q {}
`, "second", "first")
		if a == "first" {
			name := "backward.tftest.hcl"
			head[name] = fmt.Sprintf("run %q {}\nrun %q {}\n", a, b)
		}
	case 4: // Base comparisons use provider metadata, without running a plugin.
		old, now := metaPick(r, `"before"`, `var.item`, `local.name`), metaPick(r, `"after"`, `var.item`, `local.name`)
		prefix := "variable \"item\" { default = \"default\" }\nlocals { name = \"alias\" }\n"
		resource := "resource \"ex_db\" \"item\" { name = %s }\n"
		in.base = metaTree{"main.tf": prefix + fmt.Sprintf(resource, old), "terraform.tfvars": "item = \"past\"\n"}
		blocks = append(blocks, prefix, fmt.Sprintf(resource, now))
		head["terraform.tfvars"] = "item = \"present\"\n"
	case 5: // Arguments, nested conditions and schema errors.
		blocks = append(blocks, `variable "item" { type = bool }
resource "terraform_data" "entry" {
  input = var.item
  lifecycle {
    precondition {
      condition = var.item
      error_message = "condition failed"
    }
  }
}
`, "resource \"ex_db\" \"sample\" { nmae = \"sample\" }\n")
		out(metaPick(r, "terraform_data.entry.unknown", "terraform_data.entry.output", "ex_db.sample.nmae"))
	case 6: // Module boundaries, forwarded input and optional defaults.
		blocks = append(blocks, "variable \"item\" { type = number }\n", "module \"child\" {\n  source = \"./child\"\n  amount = var.item\n}\n")
		head["child/main.tf"] = `variable "amount" {
  type = number
  default = 0
}
output "actual" { value = var.amount + 1 }
`
		out(metaPick(r, "module.child.actual", "module.child.acutal", "can(module.child.actual)"))
	case 7: // Static addresses and lifecycle paths versus ordinary values.
		blocks = append(blocks, "resource \"terraform_data\" \"target\" { count = 2 }\n")
		blocks = append(blocks, metaPick(r, `moved {
  from = terraform_data.old
  to = terraform_data.target
}
`, `import {
  for_each = ["first", "second"]
  to = terraform_data.target[each.key]
  id = each.value
}
`, `removed {
  from = terraform_data.target
}
`))
		out(metaPick(r, "terraform_data.target", "terraform_data.target[2].output", "terraform_data.target.output"))
	case 8: // Function calls, object literals and guarded paths exercise repairs.
		blocks = append(blocks, "locals { obj = { name = \"one\" } }\n")
		for _, expr := range []string{`local.obj.nmae`, `try(local.obj.nmae, "other")`, `try("ok", "unused")`, `lookup({a = 1}, "a", 2)`, `tostring("text")`, `{a = 0, a = 1}`, `var.misisng`} {
			if r.IntN(2) == 0 {
				out(expr)
			}
		}
		blocks = append(blocks, "variable \"missing\" { default = \"abc\" }\n")
	case 9: // String syntax with Unicode, literal markers and references.
		blocks = append(blocks, "variable \"item\" { type = string }\n")
		out(metaPick(r, `"row\n"`, `"abcé😀\n"`, `"literal $${item}\n"`, `"${upper(var.item)}\n"`, `"first\n${var.item}\n"`, "<<-TEXT\n    indented é😀\n    TEXT"))
		out(metaPick(r, `length("abc")`, `format("%s", var.item)`, `"${local.unset}"`))
	case 10: // Nested provider bodies, alternate entry points and metadata.
		blocks = append(blocks, `provider "ex" { region = "test" }
action "ex_run" "task" {
  config {
    arg = 1
    step { n = 2 }
  }
}
check "example" {
  assert {
    condition = false
    error_message = "check failed"
  }
}
`)
		out(metaPick(r, `provider::ex::join("x", "y")`, `provider::ex::join("x")`, `terraform.workspace`))
	case 12: // Nested blocks, static and dynamic, at two levels and with labels.
		blocks = append(blocks, "variable \"item\" { type = "+metaPick(r, "list(number)", "map(number)", "set(string)")+" }\n")
		body := ""
		for range 1 + r.IntN(3) {
			value := metaPick(r, "rule.value", "rule.key", "80", "var.item", "rule.valeu", "item.value")
			body += metaPick(r,
				"  rule {\n    port = "+metaPick(r, "80", "\"x\"", "var.item")+"\n    detail { "+metaPick(r, "note", "noet")+" = \"a\" }\n  }\n",
				"  dynamic \"rule\" {\n    for_each = "+metaPick(r, "var.item", "[1, 2, 3]", "[]", "null")+"\n    content {\n      port = "+value+"\n    }\n  }\n",
				"  dynamic \"rule\" {\n    for_each = var.item\n    iterator = item\n    content {\n      "+metaPick(r, "port", "prot")+" = item.value\n      dynamic \"detail\" {\n        for_each = [item.key]\n        content { note = detail.value }\n      }\n    }\n  }\n",
				"  group { name = "+metaPick(r, "\"a\"", "[]", "each.value")+" }\n",
				"  named \"first\" { size = "+metaPick(r, "1", "\"big\"")+" }\n",
				"  tags = { dynamic = \"a\", rule = "+metaPick(r, "1", "var.item")+" }\n")
		}
		blocks = append(blocks, "resource \"ex_rules\" \"sample\" {\n"+body+"}\n")
	case 11: // Input contracts and cases, including typos that affect more than one pass.
		blocks = append(blocks, `variable "item" {
  type = string
  default = "first"
  validation {
    condition = contains(["first", "second"], var.item)
    error_message = "unknown item"
  }
}
locals { items = { first = 0 } }
`)
		out(metaPick(r, `local.items[var.item]`, `var.item == "third"`, `lookup(local.items, var.item, 1)`))
		head[metaPick(r, "env.tfvars", "terraform.tfvars")] = "item = \"second\"\n"
	}
	if r.IntN(3) == 0 {
		blocks = append(blocks, "locals { padding = [1, 2] }\n")
	}
	name := "main.tf"
	if in.repository {
		name = "reader/main.tf"
	}
	if len(blocks) > 1 && r.IntN(2) == 0 {
		head[filepath.ToSlash(filepath.Join(filepath.Dir(name), "extra.tf"))] = blocks[len(blocks)-1]
		blocks = blocks[:len(blocks)-1]
	}
	head[name] = strings.Join(blocks, "")
	return in
}

func metaCorpus(t *testing.T) []metaInput {
	t.Helper()
	var out []metaInput
	for _, dir := range []string{"../../examples", "../analysis/testdata", "../pattern/testdata", "../../cmd/tfck/testdata"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !metaNative(path) || !strings.HasSuffix(path, ".tf") {
				return err
			}
			b, err := os.ReadFile(path)
			if err == nil {
				out = append(out, metaInput{head: metaTree{filepath.Base(path): string(b)}})
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func metaNative(name string) bool {
	return strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tfvars") || strings.HasSuffix(name, ".tftest.hcl")
}
