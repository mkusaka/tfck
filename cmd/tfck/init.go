package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mkusaka/tfck/internal/provider"
)

// A workspace that no project uses. Terraform reads the state of the selected
// workspace even with -backend=false, including a local terraform.tfstate.
const initWorkspace = "tfck-no-state"

// installDependencies lets Terraform download modules and providers into a data
// directory of its own. It reads no state and leaves the user's backend
// configuration and installed packages alone.
func installDependencies(ctx context.Context, root string, output io.Writer) error {
	bin, err := exec.LookPath("terraform")
	if err != nil {
		return errors.New("tfck init needs terraform on PATH")
	}
	if bin, err = filepath.Abs(bin); err != nil {
		return err
	}
	lock := filepath.Join(root, ".terraform.lock.hcl")
	before, _ := os.ReadFile(lock)
	cmd := exec.CommandContext(ctx, bin, "init", "-backend=false", "-input=false", "-no-color")
	cmd.Dir, cmd.Stdout, cmd.Stderr = root, output, output
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == "TF_DATA_DIR" || name == "TF_WORKSPACE" || strings.HasPrefix(name, "TF_CLI_ARGS")
	}), "TF_DATA_DIR="+filepath.FromSlash(provider.OwnDataDir), "TF_WORKSPACE="+initWorkspace)
	err = cmd.Run()
	// Terraform creates empty directories for a local workspace. Remove only
	// deletes a directory without entries.
	states := filepath.Join(root, "terraform.tfstate.d")
	if os.Remove(filepath.Join(states, initWorkspace)) == nil {
		os.Remove(states)
	}
	if err != nil {
		return errors.New("terraform init failed")
	}
	if after, _ := os.ReadFile(lock); !bytes.Equal(before, after) {
		_, err = io.WriteString(output, "\nTerraform updated .terraform.lock.hcl. Commit it to keep provider versions and hashes.\n")
	}
	return err
}
