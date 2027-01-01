package fix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteRefusesReadOnlySourceBeforeAnyChange(t *testing.T) {
	const src = "locals { value = 1 }\n"
	opt := planFiles(t, map[string]string{"a.tf": src, "b.tf": src})
	if err := os.Chmod(filepath.Join(opt.Root, "b.tf"), 0o400); err != nil {
		t.Fatal(err)
	}
	at := strings.IndexByte(src, '1')
	r := Result{
		original: map[string][]byte{"a.tf": []byte(src), "b.tf": []byte(src)},
		changes:  map[string][]change{"a.tf": {{Span{at, at + 1}, "2"}}, "b.tf": {{Span{at, at + 1}, "2"}}},
	}
	if err := r.Write(t.Context(), opt.Root); err == nil || !strings.Contains(err.Error(), "b.tf: source is read-only") {
		t.Fatalf("Write: %v", err)
	}
	for _, name := range []string{"a.tf", "b.tf"} {
		if b, err := os.ReadFile(filepath.Join(opt.Root, name)); err != nil || string(b) != src {
			t.Fatalf("%s = %q, %v", name, b, err)
		}
	}
}

func TestReplaceCleansUpAfterCancellationOrFailedRename(t *testing.T) {
	for _, name := range []string{"canceled", "temporary file removed"} {
		t.Run(name, func(t *testing.T) {
			const src = "locals { value = 1 }\n"
			opt := planFiles(t, map[string]string{"main.tf": src})
			dir, err := os.OpenRoot(opt.Root)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			check := beforeReplace{ctx, func() {
				if name == "canceled" {
					cancel()
					return
				}
				entries, err := os.ReadDir(opt.Root)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), ".tfck-fix-") {
						if err := dir.Remove(entry.Name()); err != nil {
							t.Fatal(err)
						}
						return
					}
				}
				t.Fatal("replacement not prepared")
			}}
			err = replaceFile(check, dir, "main.tf", []byte(src), []byte("locals { value = 2 }\n"))
			if name == "canceled" && !errors.Is(err, context.Canceled) || name != "canceled" && (err == nil || err.Error() != "cannot replace source file") {
				t.Fatalf("replaceFile: %v", err)
			}
			if b, err := dir.ReadFile("main.tf"); err != nil || string(b) != src {
				t.Fatalf("source = %q, %v", b, err)
			}
			if entries, err := os.ReadDir(opt.Root); err != nil || len(entries) != 1 {
				t.Fatalf("leftover replacement: %v, %v", entries, err)
			}
		})
	}
}

func TestWriteRefusesMissingParent(t *testing.T) {
	const name = "absent/main.tf"
	r := Result{changes: map[string][]change{name: {{Span{}, "# edit\n"}}}}
	root := t.TempDir()
	if err := r.Write(t.Context(), root); err == nil || !strings.Contains(err.Error(), name+": cannot write through non-directory") {
		t.Fatalf("Write: %v", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("Write created files: %v, %v", entries, err)
	}
}

func TestWriteRefusesInaccessibleParent(t *testing.T) {
	const name = "module/main.tf"
	const src = "locals {}\n"
	opt := planFiles(t, map[string]string{name: src})
	parent := filepath.Join(opt.Root, "module")
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(parent, 0o700); err != nil {
			t.Error(err)
		}
	})
	root, err := os.OpenRoot(opt.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if dir, err := root.OpenRoot("module"); err == nil {
		dir.Close()
		t.Skip("process can open a directory without permissions")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	r := Result{
		original: map[string][]byte{name: []byte(src)},
		changes:  map[string][]change{name: {{Span{0, 0}, "# edit\n"}}},
	}
	if err := r.Write(t.Context(), opt.Root); err == nil || err.Error() != name+": cannot open source directory" {
		t.Fatalf("Write: %v", err)
	}
}

func TestReplaceRequiresWritableDirectory(t *testing.T) {
	const src = "locals {}\n"
	root := planFiles(t, map[string]string{"main.tf": src}).Root
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(root, 0o700); err != nil {
			t.Error(err)
		}
	})
	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if probe, err := dir.OpenFile("probe", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		probe.Close()
		t.Skip("process can write into a read-only directory")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if err := replaceFile(t.Context(), dir, "main.tf", []byte(src), nil); err == nil || err.Error() != "cannot create temporary file" {
		t.Fatalf("replaceFile: %v", err)
	}
	if b, err := dir.ReadFile("main.tf"); err != nil || string(b) != src {
		t.Fatalf("source = %q, %v", b, err)
	}
}
