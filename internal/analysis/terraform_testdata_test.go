package analysis

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run each configuration in isolation. Terraform may download providers and
// modules into the temporary copy; the supplied corpus is never modified.
func TestTerraformTestdata(t *testing.T) {
	bin, source := os.Getenv("TFCK_TERRAFORM"), os.Getenv("TFCK_TERRAFORM_TESTDATA")
	if bin == "" || source == "" {
		t.Skip("set TFCK_TERRAFORM and TFCK_TERRAFORM_TESTDATA to compare configurations")
	}
	for group := range strings.FieldsSeq("valid-files valid-modules invalid-files invalid-modules error-files warning-files") {
		dir := filepath.Join(source, group)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() != strings.HasSuffix(group, "-modules") || !entry.IsDir() && !configName(entry.Name()) {
				continue
			}
			if entry.Name() == "cloud.tf" {
				continue // Only init rejects its unknown arguments, and that needs the service.
			}
			t.Run(group+"/"+entry.Name(), func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				if entry.IsDir() {
					if err := os.CopyFS(root, os.DirFS(filepath.Join(dir, entry.Name()))); err != nil {
						t.Fatal(err)
					}
				} else {
					data, err := fs.ReadFile(os.DirFS(dir), entry.Name())
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(root, entry.Name()), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				report := check(t, Options{Root: root})
				run := func(args ...string) (bool, []terraformTestDiagnostic) {
					cmd := exec.CommandContext(t.Context(), bin, args...)
					cmd.Dir = root
					cmd.Env = append(cmd.Environ(), "TF_DATA_DIR=.terraform", "TF_IN_AUTOMATION=1", "TF_CLI_ARGS=", "TF_CLI_ARGS_init=", "TF_CLI_ARGS_validate=")
					cmd.WaitDelay = 5 * time.Second
					out, err := cmd.Output()
					if err == nil {
						return true, nil
					}
					exit, ok := err.(*exec.ExitError)
					if !ok {
						t.Fatal(err)
					}
					if exit.ExitCode() != 1 {
						t.Logf("Terraform %s exited without a configuration verdict: %v", args[0], err)
						return false, nil
					}
					var ds []terraformTestDiagnostic
					if args[0] == "init" {
						// Init emits a stream, not the single JSON document from validate.
						for line := range strings.SplitSeq(string(out), "\n") {
							var event struct{ Diagnostic terraformTestDiagnostic }
							if json.Unmarshal([]byte(line), &event) == nil && event.Diagnostic.Severity == "error" {
								ds = append(ds, event.Diagnostic)
							}
						}
					} else {
						var result struct{ Diagnostics []terraformTestDiagnostic }
						if err := json.Unmarshal(out, &result); err != nil {
							t.Fatalf("Terraform validate did not return diagnostics: %v", err)
						}
						ds = result.Diagnostics
					}
					return false, ds
				}
				initialized, initDiags := run("init", "-backend=false", "-input=false", "-json")
				accepted, validateDiags := run("validate", "-json")
				var rejected []string
				for _, d := range append(initDiags, validateDiags...) {
					if d.Severity == "error" && !d.setupError() {
						rejected = append(rejected, d.Summary)
					}
				}
				if len(rejected) == 0 && (!initialized || !accepted) {
					t.Skipf("Terraform could not initialize or validate the configuration: %v / %v", initDiags, validateDiags)
				}
				accepted = len(rejected) == 0
				if accepted && report.Errors != 0 {
					for _, d := range report.Diagnostics {
						if d.Severity == "error" && !terraformPlanOnly(d) {
							t.Errorf("Terraform accepted configuration: %s: %s (%s)", d.Code, d.Message, d.Range.File)
						}
					}
				} else if !accepted && report.Errors == 0 {
					t.Logf("Terraform rejected configuration that tfck accepted: %s", strings.Join(rejected, "; "))
				}
			})
		}
	}
}

type terraformTestDiagnostic struct{ Severity, Summary string }

func (d terraformTestDiagnostic) setupError() bool {
	if strings.HasPrefix(d.Summary, "Terraform encountered problems during initialisation") {
		return true // Init emits this heading before the actual diagnostics.
	}
	switch d.Summary {
	case "Failed to query available provider packages", "Failed to install provider", "Failed to load plugin schemas", "Missing required provider", "Required plugins are not installed", "Module not installed", "Failed to download module", "Module has no versions", "Module version not found", "Inconsistent dependency lock file", "Could not retrieve the list of available versions", "Backend initialization required":
		return true
	}
	return false
}

func terraformPlanOnly(d Diagnostic) bool {
	return d.Code == "TFCK_IMPORT" && strings.Contains(d.Message, "without -generate-config-out") ||
		d.Code == "TFCK_MOVED" && (d.Message == "Moved object still exists" || d.Message == "Cyclic dependency in move statements" || strings.HasPrefix(d.Message, "Ambiguous move statements:"))
}
