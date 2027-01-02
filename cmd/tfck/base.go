package main

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// baseRoot extracts the configuration at the merge base with rev into a
// temporary directory and returns the counterpart of root in it.
func baseRoot(ctx context.Context, root, rev string) (dir string, cleanup func(), err error) {
	cleanup = func() {}
	if root, err = filepath.Abs(root); err != nil {
		return "", cleanup, err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return "", cleanup, err
	}
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		return strings.TrimRight(string(out), "\n"), err
	}
	repo, err := git(root, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", cleanup, errors.New("--base needs a git repository")
	}
	unavailable := errors.New("cannot read the base revision; fetch its history or pass another --base")
	commit, err := git(root, "merge-base", "--end-of-options", rev, "HEAD")
	if err != nil {
		return "", cleanup, unavailable
	}
	rel, err := filepath.Rel(repo, root)
	if err != nil {
		return "", cleanup, err
	}
	temp, err := os.MkdirTemp("", "tfck-base-")
	if err != nil {
		return "", cleanup, err
	}
	cleanup = func() { os.RemoveAll(temp) }
	cmd := exec.CommandContext(ctx, "git", "archive", "--format=tar", commit)
	cmd.Dir = repo
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", cleanup, err
	}
	if err := cmd.Start(); err != nil {
		return "", cleanup, unavailable
	}
	err = extractConfiguration(pipe, temp)
	_, _ = io.Copy(io.Discard, pipe)
	if wait := cmd.Wait(); err != nil || wait != nil {
		return "", cleanup, unavailable
	}
	return filepath.Join(temp, rel), cleanup, nil
}

func extractConfiguration(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for archive := tar.NewReader(r); ; {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.FromSlash(h.Name)
		if h.Typeflag != tar.TypeReg || !configFile(filepath.Base(name)) && !variableFile(name) && filepath.Base(name) != ".terraform.lock.hcl" || !filepath.IsLocal(name) {
			continue
		}
		if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return err
		}
		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, archive)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
}

func variableFile(name string) bool {
	return strings.HasSuffix(name, ".tfvars") || strings.HasSuffix(name, ".tfvars.json")
}
