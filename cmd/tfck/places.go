package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

// area is the part of a repository that the arguments name.
type area struct {
	cwd    string
	top    string // Callers and other roots are looked for below it.
	places []place
	dirs   map[string]*configDir // Every directory with configuration.
	disk   *analysis.Disk
}

type place struct {
	text  string
	path  string // A file or directory, and
	isDir bool
	glob  *regexp.Regexp // otherwise a pattern of absolute paths.
}

func (p place) covers(path string) bool {
	switch {
	case p.glob != nil:
		return p.glob.MatchString(filepath.ToSlash(path))
	case p.isDir:
		return path == p.path || strings.HasPrefix(path, strings.TrimSuffix(p.path, string(filepath.Separator))+string(filepath.Separator))
	}
	return path == p.path
}

// globPattern translates **, *, ?, [...] and {a,b}. A match includes what is
// below it.
func globPattern(cwd, text string) (*regexp.Regexp, error) {
	base, rest := cwd, filepath.ToSlash(text)
	if filepath.IsAbs(text) {
		base = filepath.VolumeName(text) + string(filepath.Separator)
		rest = strings.TrimPrefix(filepath.ToSlash(text[len(filepath.VolumeName(text)):]), "/")
	}
	for {
		first, tail, more := strings.Cut(rest, "/")
		if !more || strings.ContainsAny(first, "*?[{") {
			break
		}
		base, rest = filepath.Join(base, first), tail
	}
	var out strings.Builder
	out.WriteString("^" + regexp.QuoteMeta(strings.TrimSuffix(filepath.ToSlash(base), "/")))
	braces := 0
	for segment := range strings.SplitSeq(rest, "/") {
		if segment == "**" {
			out.WriteString("(?:/[^/]+)*")
			continue
		}
		out.WriteString("/")
		for i := 0; i < len(segment); i++ {
			switch c := segment[i]; c {
			case '*':
				out.WriteString("[^/]*")
			case '?':
				out.WriteString("[^/]")
			case '[':
				end := strings.IndexByte(segment[i:], ']')
				if end < 2 {
					return nil, errors.New("missing ] in " + text)
				}
				class := segment[i+1 : i+end]
				if class[0] == '!' {
					class = "^" + class[1:]
				}
				out.WriteString("[" + class + "]")
				i += end
			case '{':
				braces++
				out.WriteString("(?:")
			case '}':
				braces--
				out.WriteString(")")
			case ',':
				if braces > 0 {
					out.WriteString("|")
				} else {
					out.WriteString(",")
				}
			default:
				out.WriteString(regexp.QuoteMeta(segment[i : i+1]))
			}
		}
	}
	re, err := regexp.Compile(out.String() + "(?:/.*)?$")
	if err != nil {
		return nil, errors.New("invalid pattern " + text)
	}
	return re, nil
}

// newArea finds the named places, the current directory by default. position
// is a file that leads to the repository as well.
func newArea(args []string, position string) (*area, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, errors.New("cannot read the current directory")
	}
	a := &area{cwd: cwd, disk: new(analysis.Disk)}
	if len(args) == 0 {
		args = []string{"."}
	}
	common := ""
	include := func(dir string) {
		if common == "" {
			common = dir
		}
		for !(place{path: common, isDir: true}).covers(dir) {
			common = filepath.Dir(common)
		}
	}
	for _, text := range args {
		path := text
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		path = filepath.Clean(path)
		info, err := os.Stat(path)
		switch {
		case err == nil:
			a.places = append(a.places, place{text: text, path: path, isDir: info.IsDir()})
			if !info.IsDir() {
				path = filepath.Dir(path)
			}
			include(path)
		case strings.ContainsAny(text, "*?[{"):
			glob, err := globPattern(cwd, text)
			if err != nil {
				return nil, err
			}
			a.places = append(a.places, place{text: text, glob: glob})
			for strings.ContainsAny(path, "*?[{") {
				path = filepath.Dir(path)
			}
			include(path)
		default:
			return nil, fmt.Errorf("no such file or directory: %s%s\nSee tfck --help", text, commandFor(text))
		}
	}
	if position != "" {
		path, err := filepath.Abs(position)
		if err != nil {
			return nil, err
		}
		include(filepath.Dir(path))
	}
	a.top = repositoryAbove(common)
	if a.top == "" {
		a.top = common
		if (place{path: cwd, isDir: true}).covers(common) {
			a.top = cwd
		}
	}
	if a.dirs, err = configDirs(a.top, a.disk); err != nil {
		return nil, err
	}
	// Named directories can be hidden, and calls can lead out of the top.
	for _, p := range a.places {
		if p.isDir {
			if err := a.include(p.path); err != nil {
				return nil, err
			}
		}
	}
	for _, d := range a.dirs {
		if err := a.include(d.calls...); err != nil {
			return nil, err
		}
	}
	for _, p := range a.places {
		if !slices.ContainsFunc(a.allDirs(), func(dir string) bool { return a.touches(p, dir) }) {
			return nil, fmt.Errorf("no Terraform configuration in %s\nSee tfck --help", p.text)
		}
	}
	return a, nil
}

func (a *area) include(dirs ...string) error {
	for _, dir := range dirs {
		if a.dirs[dir] != nil {
			continue
		}
		d, err := readConfigDir(dir, a.disk)
		if err != nil {
			return errors.New("cannot read the configuration files")
		}
		if d != nil {
			a.dirs[dir] = d
			if err := a.include(d.calls...); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *area) allDirs() []string { return sortedKeys(a.dirs) }

// touches reports whether a place covers a module or one of its files. The
// variable files and tests of a module can be in a directory below it.
func (a *area) touches(p place, dir string) bool {
	if p.covers(dir) || slices.ContainsFunc(a.dirs[dir].files, func(name string) bool { return p.covers(filepath.Join(dir, name)) }) {
		return true
	}
	if p.glob != nil || p.isDir {
		return false
	}
	for parent := filepath.Dir(p.path); ; parent = filepath.Dir(parent) {
		if a.dirs[parent] != nil || parent == filepath.Dir(parent) {
			return parent == dir
		}
	}
}

func (a *area) covers(path string) bool {
	return slices.ContainsFunc(a.places, func(p place) bool { return p.covers(path) })
}

// modules lists the directories with configuration that the places touch.
func (a *area) modules() (out []string) {
	for _, dir := range a.allDirs() {
		if slices.ContainsFunc(a.places, func(p place) bool { return a.touches(p, dir) }) {
			out = append(out, dir)
		}
	}
	return out
}

// roots lists what to analyze for some modules: those that a place names by
// itself, and all that no other directory calls and that lead to one of them.
func (a *area) roots(modules []string) (out []string) {
	wanted := map[string]bool{}
	for _, dir := range modules {
		wanted[dir] = true
	}
	called, affected := calledDirs(a.dirs), affectedDirs(a.dirs, wanted)
	for _, dir := range a.allDirs() {
		named := wanted[dir] && slices.ContainsFunc(a.places, func(p place) bool { return p.path == dir || !p.isDir && a.touches(p, dir) })
		if named || !called[dir] && affected[dir] {
			out = append(out, dir)
		}
	}
	return out
}

// display names an absolute path relative to the current directory.
// display prefers a name that is relative to the current directory. From a
// place far away, the absolute one is shorter and can be copied.
func (a *area) display(path string) string {
	if rel, err := filepath.Rel(a.cwd, path); err == nil && (len(rel) <= len(path) || !strings.HasPrefix(rel, "..")) {
		path = rel
	}
	return filepath.ToSlash(path)
}

// repositoryAbove finds the repository that contains a directory.
func repositoryAbove(dir string) string {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
		dir = filepath.Dir(dir)
	}
}

// commandFor explains a word that was meant as a command.
func commandFor(word string) string {
	switch word {
	case "check", "lint", "validate", "diagnose", "scan", "analyze":
		return ". tfck checks without a command: tfck [PLACE]"
	case "search", "find", "query":
		return ". Use -p PATTERN or -k SELECTOR"
	case "rule", "rules":
		return ". Use tfck docs CODE"
	}
	if slices.Contains(actions, word) {
		return ". Did you mean --" + word + "?"
	}
	if best, _ := provider.ClosestMatch(word, slices.Sorted(maps.Keys(commands))); best != "" {
		return ". Did you mean tfck " + best + "?"
	}
	return ""
}
