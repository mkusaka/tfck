package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// BenchmarkDiagnose measures the whole command, including cases. Set
// TFCK_BENCH_ROOTS to a path list of real root modules, and TFCK_BENCH_CACHE to
// a schema cache, to profile published modules instead of the generated one.
func BenchmarkDiagnose(b *testing.B) {
	tuneMemory()
	if dir := os.Getenv("TFCK_BENCH_CACHE"); dir != "" {
		b.Setenv("TFCK_CACHE_DIR", dir) // The tests use an empty one otherwise.
	}
	roots := filepath.SplitList(os.Getenv("TFCK_BENCH_ROOTS"))
	if len(roots) == 0 {
		roots = []string{generatedModule(b)}
	}
	for _, root := range roots {
		b.Run(filepath.Base(root), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if code := runIn([]string{root, "--format", "json", "--no-cache"}, io.Discard, io.Discard); code > 1 {
					b.Fatal("exit", code)
				}
			}
		})
	}
}

// The module has the shape of a typical reusable module: feature switches,
// objects with optional attributes, for expressions and dynamic blocks.
func generatedModule(b *testing.B) string {
	b.Helper()
	root := b.TempDir()
	if err := os.Mkdir(filepath.Join(root, "child"), 0o700); err != nil {
		b.Fatal(err)
	}
	var vars, main strings.Builder
	for i := range 40 {
		fmt.Fprintf(&vars, `variable "create_%[1]d" {
  type    = bool
  default = true
}
variable "items_%[1]d" {
  type = map(object({
    name = optional(string)
    size = optional(number, 1)
    tags = optional(map(string), {})
  }))
  default = {}
}
`, i)
		fmt.Fprintf(&main, `locals {
  enabled_%[1]d = { for k, v in var.items_%[1]d : k => v if var.create_%[1]d }
  names_%[1]d   = [for k, v in local.enabled_%[1]d : coalesce(v.name, k)]
}
resource "terraform_data" "r_%[1]d" {
  for_each = local.enabled_%[1]d
  input    = merge(each.value.tags, { name = try(each.value.name, each.key), size = each.value.size })
}
module "m_%[1]d" {
  source = "./child"
  count  = var.create_%[1]d ? 1 : 0
  names  = local.names_%[1]d
}
output "o_%[1]d" { value = try(terraform_data.r_%[1]d["a"].output.name, one(module.m_%[1]d[*].first), null) }
`, i)
	}
	for name, src := range map[string]string{
		"variables.tf":  vars.String(),
		"main.tf":       main.String(),
		"child/main.tf": "variable \"names\" { type = list(string) }\noutput \"first\" { value = try(var.names[0], null) }\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	return root
}
