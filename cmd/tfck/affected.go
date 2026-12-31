package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/graph"
	"github.com/zclconf/go-cty/cty"
)

func affected(args []string, out, errOut io.Writer) int {
	fail := func(msg string) int { fmt.Fprintln(errOut, msg); return 2 }
	dir := "."
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		dir, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("affected", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	base := fs.String("base", "", "base revision")
	format := fs.String("format", "text", "output format")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *base == "" || *format != "text" && *format != "json" {
		return fail("Usage: tfck affected [DIR] --base REV [--format text|json]")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	roots, err := affectedRoots(ctx, dir, *base)
	if err != nil {
		return fail(err.Error())
	}
	if *format == "json" {
		err = json.NewEncoder(out).Encode(append([]string{}, roots...))
	} else {
		for _, root := range roots {
			if _, err = fmt.Fprintln(out, root); err != nil {
				break
			}
		}
	}
	if err != nil {
		return fail("Cannot print affected roots")
	}
	return 0
}

type configDir struct {
	calls []string // absolute directories of local module calls
	text  []byte   // configuration source, to find references to other files
}

// affectedRoots lists the root modules below top whose configuration can
// change with the files that differ from base, including uncommitted ones. A
// root is a directory with configuration that no other directory calls.
func affectedRoots(ctx context.Context, top, base string) ([]string, error) {
	top, err := filepath.Abs(top)
	if err != nil {
		return nil, err
	}
	if top, err = filepath.EvalSymlinks(top); err != nil {
		return nil, err
	}
	git := func(args ...string) ([]string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = top
		out, err := cmd.Output()
		return strings.Split(strings.TrimRight(string(out), "\x00\n"), "\x00"), err
	}
	repo, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, errors.New("tfck affected needs a git repository")
	}
	// Report both sides of a rename. --end-of-options keeps base from being a flag.
	changed, err := git("diff", "--name-only", "--no-renames", "-z", "--merge-base", "--end-of-options", base)
	if err != nil {
		return nil, errors.New("cannot compare with the base revision; fetch its history or pass another --base")
	}
	untracked, err := git("ls-files", "--others", "--exclude-standard", "--full-name", "-z", repo[0])
	if err != nil {
		return nil, errors.New("cannot list untracked files")
	}
	dirs, err := configDirs(repo[0])
	if err != nil {
		return nil, err
	}
	dirty := map[string]bool{}
	for _, name := range append(changed, untracked...) {
		if name == "" {
			continue
		}
		file := filepath.Join(repo[0], filepath.FromSlash(name))
		markDirty(dirs, dirty, repo[0], file)
	}
	called := calledDirs(dirs)
	affected := affectedDirs(dirs, dirty)
	var roots []string
	for dir := range dirs {
		if rel, err := filepath.Rel(top, dir); err == nil && filepath.IsLocal(rel) && !called[dir] && affected[dir] {
			roots = append(roots, filepath.ToSlash(rel))
		}
	}
	slices.Sort(roots)
	return roots, nil
}

func calledDirs(dirs map[string]*configDir) map[string]bool {
	called := map[string]bool{}
	for dir, d := range dirs {
		for _, target := range d.calls {
			called[target] = called[target] || target != dir
		}
	}
	return called
}

// repository checks the roots below a directory against each other.
func repository(args []string, out, errOut io.Writer) int {
	fail := func(msg string) int { fmt.Fprintln(errOut, msg); return 2 }
	dir := "."
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		dir, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("repository", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	format := fs.String("format", "text", "output format")
	failOn := fs.String("fail-on", "error", "failure threshold")
	if fs.Parse(args) != nil || fs.NArg() != 0 || !slices.Contains([]string{"text", "json", "sarif", "github"}, *format) || *failOn != "error" && *failOn != "warning" {
		return fail("Usage: tfck repository [DIR] [--format text|json|sarif|github] [--fail-on error|warning]")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	top, err := filepath.Abs(dir)
	if err != nil {
		return fail(err.Error())
	}
	dirs, err := configDirs(top)
	if err != nil {
		return fail("Cannot read the configuration files")
	}
	called := calledDirs(dirs)
	var roots []string
	for path := range dirs {
		if rel, err := filepath.Rel(top, path); err == nil && filepath.IsLocal(rel) && !called[path] {
			roots = append(roots, filepath.ToSlash(rel))
		}
	}
	slices.Sort(roots)
	r, err := analysis.CheckRepository(ctx, top, roots)
	if err != nil {
		return fail("Analysis unavailable. Check input files.")
	}
	if err := printReport(out, *format, dir, r); err != nil {
		return 2
	}
	if r.Errors > 0 || *failOn == "warning" && slices.ContainsFunc(r.Diagnostics, func(d analysis.Diagnostic) bool { return d.Severity == "warning" }) {
		return 1
	}
	return 0
}

func markDirty(dirs map[string]*configDir, dirty map[string]bool, repo, file string) {
	name := filepath.Base(file)
	if name == ".tfck.hcl" {
		for dir := range dirs {
			if rel, err := filepath.Rel(filepath.Dir(file), dir); err == nil && filepath.IsLocal(rel) {
				dirty[dir] = true
			}
		}
		return
	}
	// The directory itself can be gone while callers still refer to it.
	dirty[filepath.Dir(file)] = true
	// Templates and scripts usually live below the module that reads them.
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if dirs[dir] != nil {
			dirty[dir] = true
			break
		}
		if dir == repo || dir == filepath.Dir(dir) {
			break
		}
	}
	if configFile(name) {
		return
	}
	for dir, d := range dirs {
		if bytes.Contains(d.text, []byte(name)) {
			dirty[dir] = true
		}
	}
}

// affectedDirs numbers the directories, including called ones that are missing.
func affectedDirs(dirs map[string]*configDir, dirty map[string]bool) map[string]bool {
	index := map[string]int{}
	var names []string
	number := func(dir string) int {
		i, ok := index[dir]
		if !ok {
			i = len(names)
			index[dir], names = i, append(names, dir)
		}
		return i
	}
	var calls []graph.Edge
	for dir, d := range dirs {
		from := number(dir)
		for _, target := range d.calls {
			calls = append(calls, graph.Edge{From: from, To: number(target)})
		}
	}
	marks := make([]bool, len(names))
	for i, name := range names {
		marks[i] = dirty[name]
	}
	graph.Spread(marks, calls)
	out := map[string]bool{}
	for i, name := range names {
		out[name] = marks[i]
	}
	return out
}

func configFile(name string) bool {
	return !strings.HasPrefix(name, ".") && (strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json"))
}

func configDirs(repo string) (map[string]*configDir, error) {
	dirs := map[string]*configDir{}
	parser := hclparse.NewParser()
	err := filepath.WalkDir(repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); path != repo && strings.HasPrefix(name, ".") || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !configFile(entry.Name()) {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		if dirs[dir] == nil {
			dirs[dir] = &configDir{}
		}
		d := dirs[dir]
		d.text = append(append(d.text, src...), '\n')
		// Diagnose reports syntax errors. Here a partial result is enough.
		var file *hcl.File
		if strings.HasSuffix(path, ".json") {
			file, _ = parser.ParseJSON(src, path)
		} else {
			file, _ = parser.ParseHCL(src, path)
		}
		if file == nil || file.Body == nil {
			return nil
		}
		content, _, _ := file.Body.PartialContent(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "module", LabelNames: []string{"name"}}}})
		for _, b := range content.Blocks {
			body, _, _ := b.Body.PartialContent(&hcl.BodySchema{Attributes: []hcl.AttributeSchema{{Name: "source"}}})
			if body == nil || body.Attributes["source"] == nil {
				continue
			}
			v, _ := body.Attributes["source"].Expr.Value(nil)
			if v.Type() != cty.String || !v.IsKnown() || v.IsNull() {
				continue
			}
			if source := v.AsString(); strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../") {
				d.calls = append(d.calls, filepath.Join(dir, filepath.FromSlash(source)))
			}
		}
		return nil
	})
	return dirs, err
}
