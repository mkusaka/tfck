package analysis

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/quick"

	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.WithSchemaCache(m.Run)) }

const queues = `variable "queues" {
 type = map(object({ delay = number }))
 validation {
 condition = alltrue([for q in values(var.queues) : q.delay >= 0 && q.delay <= 1200 && floor(q.delay) == q.delay])
 error_message = "invalid"
 }
}
locals {
 queues = { for k, q in var.queues : k => { seconds = q.delay } }
}
resource "aws_sqs_queue" "this" {
 for_each = local.queues
 name = each.key
 delay_seconds = each.value.seconds
}
`

func snapshot(t testing.TB, src string) Options {
	return Options{Trace: true, Root: t.TempDir(), Files: map[string][]byte{"main.tf": []byte(src)}}
}
func check(t testing.TB, opt Options) Report {
	t.Helper()
	r, err := Analyze(context.Background(), opt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestQueue(t *testing.T) {
	opt := snapshot(t, queues)
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	opt.Provider = reg
	r := check(t, opt)
	found := false
	for _, d := range r.Diagnostics {
		if d.Code == "TFCK_RANGE" && d.Certainty == "possible" {
			found = true
		}
	}
	if !found || r.Errors > 0 {
		t.Fatal(r)
	}
	opt.Vars = []string{"env.tfvars"}
	for _, n := range []int{0, 300, 900, 1200} {
		if err := os.WriteFile(filepath.Join(opt.Root, "env.tfvars"), fmt.Appendf(nil, "queues = {\n worker = { delay = %d }\n}", n), 0600); err != nil {
			t.Fatal(err)
		}
		r := check(t, opt)
		if (r.Errors > 0) != (n > 900) {
			t.Fatalf("%d: %+v", n, r)
		}
		if n > 900 {
			d := r.Diagnostics[0]
			if d.Range.File != "env.tfvars" || d.Range.Line != 2 || len(d.Related) < 2 {
				t.Fatal(d)
			}
		}
	}
}
func TestUnknownAndEmpty(t *testing.T) {
	opt := snapshot(t, strings.Replace(queues, "each.value.seconds", "each.value.secodns", 1))
	r := check(t, opt)
	found := false
	for _, d := range r.Diagnostics {
		if d.Certainty == "possible" && strings.Contains(d.Message, "attribute") {
			if !strings.Contains(d.Message, "secodns") || d.Severity != "error" || d.Suggestion != "seconds" || d.Expected != "seconds" {
				t.Fatal(d)
			}
			found = true
		}
	}
	if !found {
		t.Fatal(r)
	}
	opt.Files["main.tf"] = []byte(`resource "example" "empty" {
 for_each = toset([])
 name = each.value.typo
}`)
	if r := check(t, opt); len(r.Diagnostics) > 0 {
		t.Fatal(r)
	}
}
func TestRedactionAndCycle(t *testing.T) {
	opt := snapshot(t, `variable "password" {
 sensitive = true
 default = "secret-marker"
}
locals {
 a=local.b
 b=local.a
 hidden=var.password
}
`)
	opt.Concrete = true
	r := check(t, opt)
	b, _ := json.Marshal([]any{r, r.Nodes})
	if r.Errors == 0 || strings.Contains(string(b), "secret-marker") || strings.Contains(string(b), opt.Root) {
		t.Fatal(string(b))
	}
}
func TestModule(t *testing.T) {
	opt := snapshot(t, `module "child" {
 source="./child"
 count=2
 n=count.index
}
locals { v=module.child[1].result }
`)
	if err := os.Mkdir(filepath.Join(opt.Root, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	opt.Files["child/child.tf"] = []byte("variable \"n\" { type=number }\noutput \"result\" { value=var.n }")
	opt.Query = "local.v"
	r := check(t, opt)
	if r.Errors != 0 || r.Answer.Type != "number" || !r.Answer.Known {
		t.Fatal(r)
	}
}
func TestJSON(t *testing.T) {
	opt := snapshot(t, "")
	opt.Files["a.tf.json"] = []byte(`{"locals":{"answer":42}}`)
	opt.Query = "local.answer"
	if r := check(t, opt); r.Errors != 0 || r.Answer.Type != "number" {
		t.Fatal(r)
	}
}
func TestDeterminism(t *testing.T) {
	opt := snapshot(t, "")
	if err := quick.Check(func(a, b uint16) bool {
		opt.Files["main.tf"] = fmt.Appendf(nil, "locals { v = toset([%d,%d]) }", a, b)
		run := func() string { r := check(t, opt); v, _ := json.Marshal([]any{r, r.Nodes}); return string(v) }
		first, second := run(), run()
		return first == second
	}, nil); err != nil {
		t.Fatal(err)
	}
}
func FuzzAnalyze(f *testing.F) {
	f.Add(queues)
	f.Add("locals { a = local.a }")
	f.Add("resource")
	f.Add("variable \"on\" { type = bool }\nresource \"terraform_data\" \"a\" { count = var.on ? 1 : 0 }\noutput \"x\" { value = terraform_data.a[0].id } # tfck:ignore TFCK_TRY x\n")
	f.Add("variable \"l\" {\n  type = list(string)\n  default = null\n}\noutput \"x\" { value = var.l == [] }\nlocals { l = 2 }\n")
	f.Add("terraform {\n  required_providers {\n    a = {\n      source = \"a/b\"\n      version = \"~> 1.0, != 1.2\"\n    }\n  }\n}\nprovider \"a\" { alias = \"x\" }\nresource \"a_b\" \"c\" { provider = a.y }\n")
	f.Add("rules {\n  TFCK_TRY = \"off\"\n  TFCK-V001 = \"warn\"\n}\n")
	root := f.TempDir()
	const base = "variable \"on\" { type = bool }\nvariable \"l\" { type = list(string) }\nlocals { l = 1 }\nresource \"terraform_data\" \"a\" { input = local.l }\noutput \"x\" { value = terraform_data.a.input }\n"
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 4096 {
			t.Skip()
		}
		// An internal panic surfaces as TFCK_EVAL.
		run := func(opt Options) Report {
			opt.Root = root
			r := check(t, opt)
			errors, deferred := 0, 0
			for _, d := range r.Diagnostics {
				switch d.Severity {
				case "error":
					errors++
				case "deferred":
					deferred++
				}
				if d.Code == "TFCK_EVAL" {
					t.Fatal("recovered from a panic", d)
				}
			}
			if errors != r.Errors || deferred != r.Deferred {
				t.Fatal("counts differ from the findings", r)
			}
			return r
		}
		plain := run(Options{Files: map[string][]byte{"main.tf": []byte(src)}})
		cases := run(Options{Files: map[string][]byte{"main.tf": []byte(src)}, Cases: true})
		if plain.Errors != cases.Errors || plain.Deferred != cases.Deferred {
			t.Fatal("cases changed the other findings")
		}
		run(Options{Files: map[string][]byte{"main.tf": []byte(base), "fuzz_override.tf": []byte(src)}})
		run(Options{Files: map[string][]byte{"main.tf": []byte(base), "override.tf.json": []byte(src)}})
		if levels, err := parseRules([]byte(src)); err == nil && len(levels) > 0 {
			run(Options{Files: map[string][]byte{"main.tf": []byte(base)}, Rules: levels})
		}
	})
}
func BenchmarkAnalysis(b *testing.B) {
	opt := snapshot(b, queues)
	b.ReportAllocs()
	for b.Loop() {
		check(b, opt)
	}
}

func TestChildInputOrigin(t *testing.T) {
	o := snapshot(t, `variable "root" {type=object({config=object({seconds=number})})}
module "inner" {
 source="./inner"
 input=var.root.config
}`)
	o.Concrete = true
	o.Vars = []string{"case.inputs"}
	if err := os.Mkdir(filepath.Join(o.Root, "inner"), 0700); err != nil {
		t.Fatal(err)
	}
	o.Files["inner/main.tf"] = []byte(`variable "input" {type=object({seconds=number})}
resource "aws_sqs_queue" "this" {
 delay_seconds=var.input.seconds
}`)
	if err := os.WriteFile(filepath.Join(o.Root, "case.inputs"), []byte("root={\n config={\n seconds=999\n }\n}"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	o.Provider = r
	report := check(t, o)
	if report.Errors != 1 || report.Diagnostics[0].Range.File != "case.inputs" || report.Diagnostics[0].Range.Line != 3 || len(report.Diagnostics[0].Related) != 2 {
		t.Fatal(report.Diagnostics)
	}
}
