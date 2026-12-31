package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/analysis"
)

// The fixture echoes its payload, including fields unrelated to the error.
func TestProviderCLIRPCPrivacy(t *testing.T) {
	cli, binary := os.Getenv("TFCK_TEST_CLI"), os.Getenv("TFCK_TEST_FIXTURE")
	if cli == "" || binary == "" {
		t.Skip("run integration.sh for provider CLI privacy checks")
	}
	for _, tc := range []struct {
		name, args, mode string
		private          bool
	}{
		{"public", "settings { key = null }", "concrete", false},
		{"sensitive", `extra = sensitive("private_marker")`, "concrete", true},
		{"ephemeral", `extra = var.temp`, "concrete", true},
		{"schema sensitive", `settings { key = "private_marker" }`, "concrete", true},
		{"schema write-only", `settings { token = "private_marker" }`, "concrete", true},
		{"marked static block", `settings { note = sensitive("private_marker") }`, "concrete", true},
		{"public dynamic block", `dynamic "settings" {
    for_each = var.members
    content { note = "public" }
  }`, "symbolic", false},
		{"known dynamic block", `dynamic "settings" {
    for_each = ["private_marker"]
    content { note = sensitive(settings.value) }
  }`, "concrete", true},
		{"representative dynamic block", `dynamic "settings" {
    for_each = var.members
    content { note = sensitive("private_marker") }
  }`, "symbolic", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := fmt.Sprintf(`variable "temp" {
  ephemeral = true
  default = "private_marker"
}
variable "members" {
  type = list(string)
  default = []
}
resource "fixture_item" "sample" {
  label = "repair_marker"
  %s
}
`, tc.args)
			if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(src), 0600); err != nil {
				t.Fatal(err)
			}
			for _, format := range []string{"text", "json", "sarif", "debug"} {
				args := []string{".", "--format", format}
				if format == "debug" {
					args = []string{"debug", dir}
				}
				args = append(args, "--mode", tc.mode, "--provider-validation", "rpc", "--provider-bin", binary)
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				cmd := exec.CommandContext(ctx, cli, args...)
				cmd.Dir = dir // Names in the output are relative to it.
				out, err := cmd.CombinedOutput()
				cancel()
				if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || err == nil || !bytes.Contains(out, []byte("TFCK-V010")) {
					t.Fatalf("%s: expected one provider rejection", format)
				}
				if slices.ContainsFunc([]string{"private_marker", dir, binary}, func(marker string) bool { return bytes.Contains(out, []byte(marker)) }) {
					t.Fatalf("%s: provider output exposed private data", format)
				}
				for _, marker := range []string{"repair_marker", "actual", "tftypes.Object"} {
					if bytes.Contains(out, []byte(marker)) == tc.private {
						t.Fatalf("%s: incorrect visibility of %s", format, marker)
					}
				}
			}
		})
	}
}

// Check source mapping for a rejected public argument and redaction on startup failure.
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
				t.Skip("provider executable not configured")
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
			cmd := exec.CommandContext(ctx, cli, dir, "--provider-validation", "rpc", "--provider-bin", tc.binary, "--format", "json", "--require-complete")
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
			markers := []string{dir, tc.binary, "redaction-sentinel", "example.txt"}
			if tc.exit != 1 {
				markers = append(markers, fmt.Sprintf("%q", tc.permission))
			}
			for _, marker := range markers {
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
				if d.Code != "TFCK-V010" || d.Severity != "error" || d.Message != "Provider rejected this configuration (file_permission)." || d.Range.File != "main.tf" || d.Range.Line != 4 {
					t.Fatal("provider rejection was not mapped to the permission expression")
				}
				if d.Actual != fmt.Sprintf("%q", tc.permission) || d.ProviderMessage == "" {
					t.Fatal("provider rejection lacks repair details")
				}
			}
		})
	}
}
