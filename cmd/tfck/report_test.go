package main

import (
	"bytes"
	"strings"
	"testing"
)

// A place is printed once, and the reason of skipped checks once.
func TestTextReportRepeats(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"main.tf": `module "a" { source = "./m" }
module "b" { source = "./m" }
variable "x" {
  type = string
  validation {
    condition     = length(var.x) > 3
    error_message = "m"
  }
}
variable "y" {
  type = string
  validation {
    condition     = length(var.y) > 3
    error_message = "m"
  }
}
`,
		"m/main.tf": `locals { x = try("a", "b") }
`,
	})
	for level, want := range map[string]int{"warn": 1, "info": 2} {
		var out, stderr bytes.Buffer
		runIn([]string{root, "--level", level}, &out, &stderr)
		if strings.Count(out.String(), "[TFCK_TRY]") != 1 || strings.Count(out.String(), "deferred [TFCK_CONDITION]") != want ||
			strings.Contains(out.String(), "(and 1 more") != (level == "warn") || !strings.Contains(out.String(), "2 deferred") {
			t.Errorf("%s: %s%s", level, out.String(), stderr.String())
		}
	}
}
