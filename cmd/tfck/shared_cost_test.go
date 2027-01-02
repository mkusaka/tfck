package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A module with large tables is evaluated for each root that calls it. What does
// not depend on the inputs must not be computed again each time. Memory
// that is allocated stands for work, because time varies too much on CI.
func TestSharedModuleCost(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1)) // Parallel roots can compute a table at the same time.
	cost := func(callers int) float64 {
		root := t.TempDir()
		var names strings.Builder
		for i := range 300 {
			fmt.Fprintf(&names, "    kind_%d = { slug = \"k%d\", max = %d }\n", i, i, 20+i%40)
		}
		files := map[string]string{"main.tf": `variable "suffix" {
  type = string
}
locals {
  kinds = {
` + names.String() + `  }
  cleaned  = { for k, v in local.kinds : k => replace(lower("${v.slug}-${k}"), "/[^a-z0-9]/", "") }
  short    = { for k, v in local.cleaned : k => substr(v, 0, min(length(v), local.kinds[k].max)) }
  valid    = { for k, v in local.short : k => length(regexall("^[a-z0-9]+$", v)) > 0 }
  problems = [for k, v in local.valid : k if !v]
  seeded   = { for k, v in local.short : k => lower("${v}-${terraform_data.seed.id}") }
  unique   = { for k, v in local.seeded : k => substr(v, 0, local.kinds[k].max) }
}
resource "terraform_data" "seed" {}
output "name" {
  value = "${local.short["kind_7"]}${var.suffix}"
}
output "problems" {
  value = concat(local.problems, [local.unique["kind_7"]])
}
`}
		for i := range callers {
			files[fmt.Sprintf("examples/e%02d/main.tf", i)] = fmt.Sprintf("module \"names\" {\n  source = \"../..\"\n  suffix = \"s%d\"\n}\n", i)
		}
		for name, text := range files {
			path := filepath.Join(root, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if code := runIn([]string{root, "--format", "json"}, io.Discard, io.Discard); code != 0 {
			t.Fatal("exit", code)
		}
		runtime.ReadMemStats(&after)
		return float64(after.TotalAlloc - before.TotalAlloc)
	}
	cost(1) // Fills what the process computes once.
	first := cost(1)
	each := (cost(9) - first) / 8
	t.Logf("first caller %.1f MB, each other one %.1f MB", first/1e6, each/1e6)
	// 3.4 of 16.5 MB when this was written, 4.6 of 17.7 without sharing what
	// depends on the resource, and more without any sharing.
	if each > first*0.23 {
		t.Errorf("each further caller costs %.0f%% of the first", 100*each/first)
	}
}
