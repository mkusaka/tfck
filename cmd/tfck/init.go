package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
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

// install is tfck init.
func install(args []string, out, errOut io.Writer) int { return prepare(args, out, errOut, true) }

// cacheSchemas is tfck schema.
func cacheSchemas(args []string, out, errOut io.Writer) int { return prepare(args, out, errOut, false) }

// prepare fills the schema cache, and downloads what it needs before if asked.
func prepare(args []string, out, errOut io.Writer, download bool) int {
	var source bool
	var base string
	fs := flag.NewFlagSet("tfck", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if download {
		fs.BoolVar(&source, "provider-source", false, "")
		fs.StringVar(&base, "base", "", "")
	}
	root := "."
	given := false
	for {
		if err := fs.Parse(args); err != nil {
			return failure(errOut, fmt.Errorf("%w%s\nSee tfck --help", err, correction(err)))
		}
		if fs.NArg() == 0 {
			break
		}
		if given || fs.Arg(0) == "" {
			return failure(errOut, "give one directory\nSee tfck --help")
		}
		root, given, args = fs.Arg(0), true, fs.Args()[1:]
	}
	if base != "" && !source {
		return failure(errOut, "--base needs --provider-source")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if download {
		if err := installDependencies(ctx, root, errOut); err != nil {
			return failure(errOut, err)
		}
	}
	reg, err := provider.Load("", "")
	if err != nil {
		return failure(errOut, "Cannot load schema or catalog")
	}
	defer reg.Close()
	cached, warnings, err := reg.AttachDiscovered(ctx, root)
	if err != nil {
		return failure(errOut, provider.DiscoveryMessage(err))
	}
	for _, warning := range warnings {
		fmt.Fprintln(errOut, warning)
	}
	for _, entry := range cached {
		if _, err := fmt.Fprintln(out, "Cached", entry); err != nil {
			return failure(errOut, "Cannot print cached providers")
		}
	}
	if source {
		older := ""
		if base != "" {
			dir, cleanup, err := baseRoot(ctx, root, base)
			defer cleanup()
			if err != nil {
				return failure(errOut, err)
			}
			older = dir
		}
		if err := provider.ReadProviderSources(ctx, root, older, errOut); err != nil {
			return failure(errOut, provider.DiscoveryMessage(err))
		}
	}
	if len(warnings) > 0 {
		return 2
	}
	if download && !source {
		fmt.Fprintln(errOut, "Add --provider-source once to check values against the limits in the source of the providers. It downloads tens of megabytes for each.")
	}
	return 0
}
