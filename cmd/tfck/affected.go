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
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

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
	files []string // names of configuration files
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
	dirs, err := configDirs(repo[0], new(analysis.Disk))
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

// Larger trees are home directories rather than repositories.
const maxEntries = 500_000

func configDirs(repo string, disk *analysis.Disk) (map[string]*configDir, error) {
	var paths []string
	entries := 0
	err := filepath.WalkDir(repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return errors.New("cannot read the configuration files")
		}
		if entries++; entries > maxEntries {
			return errors.New("too many files; run tfck in a git repository or name a directory")
		}
		if !entry.IsDir() {
			return nil
		}
		if name := entry.Name(); path != repo && strings.HasPrefix(name, ".") || name == "node_modules" {
			return filepath.SkipDir
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	found, errs := make([]*configDir, len(paths)), make([]error, len(paths))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(paths)); i = next.Add(1) - 1 {
				found[i], errs[i] = readConfigDir(paths[i], disk)
			}
		})
	}
	wg.Wait()
	dirs := map[string]*configDir{}
	for i, d := range found {
		if errs[i] != nil {
			return nil, errors.New("cannot read the configuration files")
		}
		if d != nil {
			dirs[paths[i]] = d
		}
	}
	return dirs, nil
}

// readConfigDir returns nil for a directory without configuration.
func readConfigDir(dir string, disk *analysis.Disk) (*configDir, error) {
	entries, err := disk.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var d *configDir
	parser := hclparse.NewParser()
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if !entry.Type().IsRegular() || !configFile(entry.Name()) {
			continue
		}
		src, err := disk.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if d == nil {
			d = &configDir{}
		}
		d.files = append(d.files, entry.Name())
		d.text = append(append(d.text, src...), '\n')
		if !bytes.Contains(src, []byte("module")) {
			continue
		}
		// The analysis reports syntax errors. Here a partial result is enough.
		var file *hcl.File
		if strings.HasSuffix(path, ".json") {
			file, _ = parser.ParseJSON(src, path)
		} else {
			file, _ = parser.ParseHCL(src, path)
		}
		if file == nil || file.Body == nil {
			continue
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
	}
	return d, nil
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
