package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

// runAt runs tfck in the current directory.
func runAt(t *testing.T, args string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	code := run(strings.Fields(args), &out, &stderr)
	return code, out.String(), stderr.String()
}

const typo = "locals { item = { name = 1 } }\noutput \"o\" { value = local.item.nmae }\n"

func TestRootsShareModules(t *testing.T) {
	root := t.TempDir()
	const call = "module \"m\" { source = \"../../m\" }\n"
	fixFixture(t, root, map[string]string{".git/HEAD": "", "envs/a/main.tf": call, "envs/b/main.tf": call, "m/main.tf": typo})
	t.Chdir(root)

	// A module of two roots is reported and fixed once.
	code, out, stderr := runAt(t, "--format json")
	var report analysis.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 1 || stderr != "" || report.Errors != 1 || len(report.Diagnostics) != 1 {
		t.Fatal(code, out, stderr)
	}
	if d := report.Diagnostics[0]; d.Range.File != "m/main.tf" {
		t.Fatal(d)
	}
	code, out, stderr = runAt(t, "--fix --dry-run")
	if code != 1 || strings.Count(out, "+++ b/m/main.tf") != 1 || stderr != "" {
		t.Fatal(code, out, stderr)
	}
	code, out, stderr = runAt(t, "--fix --dry-run --format json")
	var edits []struct{ File string }
	if err := json.Unmarshal([]byte(out), &edits); err != nil || code != 1 || len(edits) != 1 || edits[0].File != "m/main.tf" {
		t.Fatal(code, out, stderr)
	}
	// A root alone does not write to a module that the places leave out.
	code, out, stderr = runAt(t, "envs/a --fix")
	if !strings.Contains(stderr, "outside the selected places") || fixRead(t, root, "m/main.tf") != typo {
		t.Fatal(code, out, stderr)
	}
	// Variable files apply to one root, named by its directory.
	fixFixture(t, root, map[string]string{"envs/a/v.tfvars": "", "envs/b/v.tfvars": ""})
	for args, want := range map[string]int{"envs/a --var-file v.tfvars": 1, ". --var-file v.tfvars": 2, "envs --var-file v.tfvars": 2, "envs/a/main.tf --var-file v.tfvars": 2, "envs/a envs/b --var-file v.tfvars": 2} {
		if code, _, stderr := runAt(t, args); code != want {
			t.Error(args, code, stderr)
		}
	}
	// With several roots, a failure names its root.
	fixFixture(t, root, map[string]string{"envs/b/.tfck.hcl": "rules {"})
	if code, _, stderr := runAt(t, "envs"); code != 2 || !strings.HasPrefix(stderr, "envs/b: ") {
		t.Error(code, stderr)
	}
	if code, _, stderr := runAt(t, "envs/b"); code != 2 || strings.HasPrefix(stderr, "envs/b: ") || stderr == "" {
		t.Error(code, stderr)
	}
}

func TestSharedModuleCase(t *testing.T) {
	root := t.TempDir()
	const input = "variable \"enabled\" { type = bool }\n"
	const call = input + "module \"m\" {\n source = \"../../m\"\n enabled = var.enabled\n}\n"
	fixFixture(t, root, map[string]string{
		".git/HEAD": "", "envs/a/main.tf": call, "envs/b/main.tf": call,
		"m/main.tf": input + "resource \"terraform_data\" \"a\" { count = var.enabled ? 1 : 0 }\noutput \"x\" { value = terraform_data.a[0].id }\n",
	})
	t.Chdir(root)
	code, out, stderr := runAt(t, "envs --offline --format json")
	var report analysis.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 0 || stderr != "" || len(report.Diagnostics) != 1 {
		t.Fatal(code, out, stderr)
	}
	d := report.Diagnostics[0]
	if !strings.HasSuffix(d.Message, ", when var.enabled is false") || len(d.Cases) != 1 || string(d.Cases[0].Inputs["enabled"]) != "false" || d.MoreCases != 0 {
		t.Fatal(out)
	}
}

func TestFindingOrderAndLevels(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		".git/HEAD": "",
		"b/main.tf": "output \"o\" { value = [var.y, var.x] }\nvariable \"n\" { type = number }\noutput \"w\" { value = var.n == \"5\" }\n",
		"a/main.tf": "output \"o\" { value = var.z }\n",
		"a/two.tf":  "locals { d = 1 }\nlocals { d = 2 }\n",
	})
	t.Chdir(root)
	code, out, stderr := runAt(t, "--format json")
	var report analysis.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 1 {
		t.Fatal(code, out, stderr)
	}
	var places []string
	related := 0
	for _, d := range report.Diagnostics {
		places = append(places, d.Range.File)
		for _, r := range d.Related {
			related++
			if !strings.HasPrefix(r.File, "a/") {
				t.Error("related place is not relative to the directory:", r.File)
			}
		}
	}
	if !slices.IsSortedFunc(report.Diagnostics, func(a, b analysis.Diagnostic) int {
		if c := strings.Compare(a.Range.File, b.Range.File); c != 0 {
			return c
		}
		return (a.Range.Line-b.Range.Line)*1000 + a.Range.Column - b.Range.Column
	}) || related == 0 || len(places) < 5 {
		t.Error(places, related, out)
	}
	// A level hides findings from the report, not from the exit code.
	for args, want := range map[string]int{"b --level error": 1, "b/main.tf:3:1 --level error": 0, "b/main.tf:3:1 --level error --fail-on warn": 1} {
		code, out, stderr := runAt(t, args)
		if code != want || strings.Contains(out, "TFCK_COMPARE") {
			t.Error(args, code, out, stderr)
		}
	}
}

func TestSelectedFix(t *testing.T) {
	root := t.TempDir()
	const source = "locals { item = { name = 1 } }\noutput \"a\" { value = local.item.nmae }\noutput \"b\" { value = local.item.nmae }\n"
	fixFixture(t, root, map[string]string{"main.tf": source})
	t.Chdir(root)
	// A change that --dry-run holds back exits 1, and nothing to change exits 0.
	for args, want := range map[string]int{"main.tf:3:1 --fix --dry-run": 1, "-p local.item.nmae --delete --dry-run": 2, "main.tf:1:1 --rename thing --dry-run": 2} {
		if code, out, stderr := runAt(t, args); code != want {
			t.Error(args, code, out, stderr)
		}
	}
	at := strings.LastIndex(source, "nmae")
	want := source[:at] + "name" + source[at+4:]
	if code, out, stderr := runAt(t, "main.tf:3:1 --fix"); code != 0 || fixRead(t, root, "main.tf") != want {
		t.Fatal(code, out, stderr, fixRead(t, root, "main.tf"))
	}
}

func TestDebugTargets(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{
		"sub/main.tf":   "variable \"v\" { type = number }\nlocals { marker = var.v }\noutput \"w\" { value = var.v == \"1\" }\n",
		"sub/v.tfvars":  "v = 1\n",
		"bad/main.tf":   "",
		"bad/.tfck.hcl": "rules {",
	})
	t.Chdir(root)
	for args, want := range map[string]int{
		"debug sub": 0, "debug --profile strict sub": 0, "debug sub --fail-on warn": 1, "debug sub --format json --mode concrete": 1,
		"debug sub --require-complete": 0, "debug bad": 2, "type local.marker --root bad": 2,
		"explain local.marker --root sub --var-file v.tfvars": 0,
	} {
		code, out, stderr := runAt(t, args)
		if code != want || code != 2 && !json.Valid([]byte(out)) {
			t.Error(args, code, out, stderr)
		}
		if code == 0 && !strings.Contains(out, "marker") {
			t.Error(args, "looked elsewhere:", out)
		}
	}
}

func TestChildModuleFixedOnce(t *testing.T) {
	root := t.TempDir()
	fixFixture(t, root, map[string]string{"main.tf": "module \"m\" { source = \"./m\" }\n", "m/main.tf": typo})
	t.Chdir(root)
	code, out, stderr := runAt(t, "--fix --dry-run --format json")
	var edits []struct{ File string }
	if err := json.Unmarshal([]byte(out), &edits); err != nil || code != 1 || len(edits) != 1 || edits[0].File != "m/main.tf" {
		t.Fatal(code, out, stderr)
	}
	code, out, stderr = runAt(t, "--fix")
	if code != 0 || !strings.HasPrefix(out, "m/main.tf:2:33 fixed [TFCK_EXPRESSION] name\n") || stderr != "" {
		t.Fatal(code, out, stderr)
	}
}
