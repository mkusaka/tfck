package analysis

import (
	"bytes"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// Replay the same generated edit history in CI. Each revision must match
// cold analysis including IDs, locations, provider versions and graph edges.
func TestEditorRevisionParity(t *testing.T) {
	opt := snapshot(t, `variable "delay" { type = number }
module "queue" {
  source = "./child"
  delay = local.alias
}
output "result" { value = module.queue.result }
`)
	var catalog bytes.Buffer
	if err := provider.GenerateCatalog(&catalog, "../provider/testdata/aws-manifest.json"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(opt.Root, "catalog.json")
	if err := os.WriteFile(path, catalog.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := provider.Load("../provider/testdata/aws-schema.json", path)
	if err != nil {
		t.Fatal(err)
	}
	opt.Provider = reg
	opt.Concrete = true
	opt.Query = "module.queue.result"
	child := filepath.Join("child", "main.tf")
	const childBody = `variable "delay" { type = number }
resource "aws_sqs_queue" "example" { delay_seconds = var.delay }
output "result" { value = var.delay }
`
	choices := []struct {
		name  string
		edits []string
	}{
		{"aliases.tf", []string{`locals { alias = var.delay }`, "locals {\n alias=local.next\n next=local.alias\n}", `locals { alias = 999 }`, `locals { alias = local.missing }`, ""}},
		{"dev.auto.tfvars.json", []string{`{"delay":999}`, `{"delay":0}`, `{"delay":"invalid"}`, `{"delay":null}`}},
		{child, []string{childBody, `variable "delay" { type = string }`, `module "back" { source = "../" }`, `locals { unfinished =`, ""}},
		{catalogLockName, []string{`provider "registry.terraform.io/hashicorp/aws" { version = "4.67.0" }`, `provider "registry.terraform.io/hashicorp/aws" { version = "5.0.0" }`, `provider "invalid" {`, ""}},
	}
	for _, choice := range choices {
		opt.Files[choice.name] = []byte(choice.edits[0])
	}
	rng := rand.New(rand.NewPCG(13, 37))
	cache := new(SyntaxCache)
	seen := map[string]bool{}
	for step := range 96 {
		opt.Trace = rng.IntN(2) == 1
		opt.Cache = nil
		want := check(t, opt)
		opt.Cache = cache
		got := check(t, opt)
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("revision %d diverged", step)
		}
		for _, d := range got.Diagnostics {
			seen[d.Code] = true
		}
		edit := choices[rng.IntN(len(choices))]
		src := edit.edits[rng.IntN(len(edit.edits))]
		if src == "" {
			delete(opt.Files, edit.name)
		} else {
			opt.Files[edit.name] = []byte(src)
		}
	}
	for _, code := range []string{"TFCK_CYCLE", "TFCK-V007", "TFCK-V011", "TFCK_TYPE"} {
		if !seen[code] {
			t.Errorf("history never exercised %s", code)
		}
	}
}

// Every prefix models a paused keystroke. Compare parser recovery, a
// repeated request, and a return to an earlier version of the same file.
func TestIncompleteExpressionParity(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"main.tf", `locals {
  n = 12
  copy = local.n
  text = "emoji 😀 ${local.copy}"
}
output "result" { value = local.text }
`},
		{"main.tf.json", `{"locals":{"n":12,"copy":"${local.n}","text":"emoji 😀 ${local.copy}"},"output":{"result":{"value":"${local.text}"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := new(SyntaxCache)
			o := Options{Root: t.TempDir(), Files: map[string][]byte{}, Query: "local.text"}
			prefixes := []int{len(tc.src)}
			for i := range tc.src {
				prefixes = append(prefixes, i)
			}
			for i := len(tc.src); i >= 0; i -= 7 {
				prefixes = append(prefixes, i)
			}
			for _, n := range prefixes {
				o.Files[tc.name] = []byte(tc.src[:n])
				o.Cache = nil
				want := check(t, o)
				o.Cache = cache
				for range 2 {
					if got := check(t, o); !reflect.DeepEqual(got, want) {
						t.Fatalf("cached parser recovery differs at prefix %d", n)
					}
				}
			}
		})
	}
}
