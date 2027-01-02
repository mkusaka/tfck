package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

// A workspace that no project uses. Terraform reads the state of the selected
// workspace even with -backend=false, including a local terraform.tfstate.
const initWorkspace = "tfck-no-state"

// installNeeds downloads modules from registries and Git into a data directory of
// its own, and reads the schemas of the providers. It reads no state and no
// backend configuration.
func installNeeds(ctx context.Context, root string, keep bool, log io.Writer) (cached []string, err error) {
	installer, err := provider.NewModuleInstaller()
	if err != nil {
		return nil, err
	}
	defer installer.Close()
	var needs analysis.Needs
	tried := map[string]bool{}
	for { // An installed module can call others.
		if needs, err = analysis.FindNeeds(ctx, root); err != nil {
			return nil, errors.New("cannot read the configuration files")
		}
		if len(needs.Modules) == 0 {
			break
		}
		var errs []error
		for _, call := range needs.Modules {
			err := errors.New("the package does not have this module or version")
			if !tried[call.Key] {
				tried[call.Key] = true
				fmt.Fprintln(log, "Installing module", call.Key)
				err = installModule(ctx, installer, root, call)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("module %s (%s): %w", call.Key, call.Source, err))
			}
		}
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
	}
	return provider.InstallSchemas(ctx, root, needs.Providers, keep, log)
}

type manifestEntry struct {
	Key, Source string
	Version     string `json:",omitempty"`
	Dir         string
}

// installModule adds a module to tfck's own manifest, which has the form of
// Terraform's.
func installModule(ctx context.Context, installer *provider.ModuleInstaller, root string, call provider.ModuleCall) error {
	dir := path.Join(provider.OwnDataDir, "modules", call.Key)
	if !filepath.IsLocal(call.Key) {
		return errors.New("invalid name")
	}
	subdir, release, err := installer.Install(ctx, call, filepath.Join(root, filepath.FromSlash(dir)))
	if err != nil {
		return err
	}
	name := filepath.Join(root, filepath.FromSlash(provider.OwnDataDir), "modules", "modules.json")
	var manifest struct{ Modules []manifestEntry }
	if data, err := os.ReadFile(name); err == nil {
		_ = json.Unmarshal(data, &manifest) // A broken one is replaced.
	}
	manifest.Modules = slices.DeleteFunc(manifest.Modules, func(e manifestEntry) bool { return e.Key == call.Key })
	manifest.Modules = append(manifest.Modules, manifestEntry{call.Key, call.Recorded, release, path.Join(dir, subdir)})
	data, err := json.Marshal(manifest)
	if err == nil {
		err = os.WriteFile(name, data, 0o600)
	}
	if err != nil {
		return errors.New("cannot write the list of modules")
	}
	return nil
}

// installDependencies lets Terraform download modules and providers into a data
// directory of its own. It reads no state and leaves the user's backend
// configuration and installed packages alone.
func installDependencies(ctx context.Context, bin, root string, output io.Writer) error {
	bin, err := filepath.Abs(bin)
	if err != nil {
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
	var source, keep bool
	var base string
	fs := flag.NewFlagSet("tfck", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if download {
		fs.BoolVar(&source, "provider-source", false, "")
		fs.BoolVar(&keep, "keep-providers", false, "")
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
	var warnings []error
	if download {
		cached, err := installNeeds(ctx, root, keep, errOut)
		if err != nil {
			bin, missing := exec.LookPath("terraform")
			if missing != nil || ctx.Err() != nil {
				return failure(errOut, err)
			}
			fmt.Fprintf(errOut, "%v\nUsing terraform init instead.\n", err)
			if err := installDependencies(ctx, bin, root, errOut); err != nil {
				return failure(errOut, err)
			}
			download = false // What it installed has to be read.
		}
		for _, entry := range cached {
			if _, err := fmt.Fprintln(out, "Cached", entry); err != nil {
				return failure(errOut, "Cannot print cached providers")
			}
		}
	}
	if !download {
		reg, err := provider.Load("", "")
		if err != nil {
			return failure(errOut, "Cannot load schema or catalog")
		}
		defer reg.Close()
		var cached []string
		if cached, warnings, err = reg.AttachDiscovered(ctx, root); err != nil {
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
