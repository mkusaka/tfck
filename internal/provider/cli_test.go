package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/analysis"
)

// Run the shipping CLI in an empty module. Even the failure path must not
// print the source values, provider location, or working directory.
func TestProviderCLI(t *testing.T) {
	cli := os.Getenv("TFCK_TEST_CLI")
	if cli == "" {
		t.Skip("run integration.sh for CLI integration")
	}
	plugin := os.Getenv("TFCK_TEST_LOCAL")
	for _, tc := range []struct {
		name, permission, binary string
		exit                     int
	}{
		{"unavailable", "0600", filepath.Join(t.TempDir(), "unavailable"), 2},
		{"accepted", "0600", plugin, 0},
		{"rejected", "9999", plugin, 1},
		{"interrupted", "abort", os.Getenv("TFCK_TEST_FIXTURE"), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.binary == "" {
				t.Fatal("missing provider executable")
			}
			dir := t.TempDir()
			src := fmt.Sprintf(`resource "local_file" "sample" {
  filename = "example.txt"
  content = "redaction-sentinel"
  file_permission = %q
}
`, tc.permission)
			if tc.exit == 3 {
				src = `resource "fixture_item" "sample" { label = "abort" }`
			}
			if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(src), 0600); err != nil {
				t.Fatal("cannot create module")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, cli, "diagnose", dir, "--provider-validation", "rpc", "--provider-bin", tc.binary, "--format", "json", "--require-complete")
			cmd.Dir = dir
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if cmd.ProcessState == nil {
				t.Fatal("provider CLI did not start")
			}
			if got := cmd.ProcessState.ExitCode(); got != tc.exit || (err == nil) != (tc.exit == 0) {
				t.Fatalf("provider CLI exited %d, want %d", got, tc.exit)
			}
			for _, marker := range []string{dir, tc.binary, "redaction-sentinel", "example.txt", fmt.Sprintf("%q", tc.permission)} {
				if bytes.Contains(out, []byte(marker)) || bytes.Contains(stderr.Bytes(), []byte(marker)) {
					t.Fatal("provider output exposed input")
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 || entries[0].Name() != "main.tf" {
				t.Fatal("provider analysis generated extra files")
			}
			if tc.exit == 2 {
				if len(out) != 0 || stderr.String() != "Provider unavailable\n" {
					t.Fatal("unexpected provider startup diagnostic")
				}
				return
			}
			var report analysis.Report
			if stderr.Len() != 0 || json.Unmarshal(out, &report) != nil || report.Version != "1.0" {
				t.Fatal("unexpected provider report")
			}
			if tc.exit == 3 {
				if report.Errors != 0 || report.Deferred != 1 || len(report.Diagnostics) != 1 || report.Diagnostics[0].Code != "TFCK-V009" || report.Diagnostics[0].Severity != "deferred" {
					t.Fatal("plugin exit must defer the RPC")
				}
				return
			}
			if report.Deferred != 0 || report.Errors != tc.exit || len(report.Diagnostics) != tc.exit {
				t.Fatal("unexpected provider counts")
			}
			if tc.exit == 1 {
				d := report.Diagnostics[0]
				if d.Code != "TFCK-V010" || d.Severity != "error" || d.Message != "Provider rejected this configuration." || d.Range.File != "main.tf" || d.Range.Line != 4 {
					t.Fatal("provider rejection was not mapped to the permission expression")
				}
			}
		})
	}
}
