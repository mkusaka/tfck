//go:build darwin || linux

package fix

import (
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
)

func TestReplaceRejectsPartialWrite(t *testing.T) {
	const child = "TFCK_TEST_FIX32_FILE_LIMIT"
	if os.Getenv(child) == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestReplaceRejectsPartialWrite$")
		cmd.Env = append(os.Environ(), child+"=1", "GORACE=atexit_sleep_ms=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("write with file-size limit: %v\n%s", err, out)
		}
		return
	}

	const src = "locals {}\n"
	root := planFiles(t, map[string]string{"main.tf": src}).Root
	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	limited := limit
	limited.Cur = min(limit.Max, 128)
	signal.Ignore(syscall.SIGXFSZ)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited); err != nil {
		t.Fatal(err)
	}
	err = replaceFile(t.Context(), dir, "main.tf", []byte(src), []byte(strings.Repeat("# new\n", 1024)))
	if restore := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); restore != nil {
		t.Fatal(restore)
	}
	if err == nil || err.Error() != "cannot prepare replacement file" {
		t.Fatalf("replaceFile: %v", err)
	}
	if b, err := dir.ReadFile("main.tf"); err != nil || string(b) != src {
		t.Fatalf("source = %q, %v", b, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
		t.Fatalf("leftover replacement: %v, %v", entries, err)
	}
}
