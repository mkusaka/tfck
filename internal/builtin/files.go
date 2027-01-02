package builtin

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

const maxFile = 4 << 20

// The library of Terraform is older, and treats escapes and all but simple
// classes and braces in another way.
var (
	simpleClass  = regexp.MustCompile(`\[\^?(?:[\w.](?:-[\w.])?)+\]`)
	alternative  = `(?:(?:\*?[^{},/\\*])+\*?|\*)`
	simpleBraces = regexp.MustCompile(`\{` + alternative + `(?:,` + alternative + `)*\}`)
)

func oddPattern(pattern string) bool {
	rest := simpleBraces.ReplaceAllString(simpleClass.ReplaceAllString(pattern, "x"), "x")
	return strings.ContainsAny(rest, `\{}[]`)
}

// openClass matches a pattern that starts with a class and never ends it, which
// Terraform rejects as soon as there is a file.
func openClass(pattern string) bool {
	return strings.HasPrefix(pattern, "[") && !strings.Contains(pattern, "]")
}

// Reads remembers what file functions found, for callers that evaluate the same
// expressions many times. Without one, every call looks at the disk.
type Reads struct {
	results sync.Map
	parent  *Reads // Holds the results instead.
	note    func(Look, func() [sha256.Size]byte)
	// Excerpt leaves what an absent file holds open.
	Excerpt bool
}

// Watch returns a view that shares the results, and passes each look with a
// digest of its result to note.
func (r *Reads) Watch(note func(Look, func() [sha256.Size]byte)) Reads {
	return Reads{parent: r, note: note}
}

// Look is one look at the disk, below a directory that links cannot leave.
type Look struct{ Name, Base, File, Pattern string }

// Repeat looks again, for the note.
func (r *Reads) Repeat(at Look) { r.get(at) }

type found struct {
	value    value // Unset for a template, which still needs its variables.
	template []byte
	err      error
}

func (f found) digest() [sha256.Size]byte {
	data, _ := ctyjson.Marshal(f.value, f.value.Type()) // Nothing for a template or an unknown value.
	return sha256.Sum256(fmt.Appendf(nil, "%t %s\x00%s", f.err != nil, data, f.template))
}

func (r *Reads) get(at Look) found {
	read := func() any {
		v, template, err := at.read()
		if r != nil && r.Excerpt && err != nil {
			v, template, err = cty.UnknownVal(str), nil, nil
			if at.Name == "templatefile" {
				v = cty.DynamicVal
			}
		}
		return found{v, template, err}
	}
	if r == nil {
		return read().(found)
	}
	if r.parent != nil {
		out := r.parent.get(at)
		r.note(at, out.digest)
		return out
	}
	entry, ok := r.results.Load(at)
	if !ok {
		entry, _ = r.results.LoadOrStore(at, sync.OnceValue(read))
	}
	return entry.(func() any)().(found)
}

func (at Look) read() (value, []byte, error) {
	unknownOf := str
	switch at.Name {
	case "fileexists":
		unknownOf = boolean
	case "fileset":
		unknownOf = cty.Set(str)
	case "templatefile":
		unknownOf = dyn
	}
	r, e := os.OpenRoot(at.Base)
	if e != nil {
		return cty.UnknownVal(unknownOf), nil, nil
	}
	defer r.Close()
	if at.Name == "fileset" {
		if at.Pattern == ".." || strings.HasPrefix(at.Pattern, "../") || !openClass(at.Pattern) && oddPattern(at.Pattern) {
			return cty.UnknownVal(unknownOf), nil, nil
		}
		d, e := r.OpenRoot(at.File)
		if e != nil {
			// Globbing below an absent directory or a regular file
			// has no matches. Preserve unknown on access errors.
			info, statErr := r.Stat(at.File)
			if os.IsNotExist(statErr) || (statErr == nil && info.Mode().IsRegular()) {
				if statErr == nil && at.Pattern == "." {
					return cty.SetVal([]value{cty.StringVal(".")}), nil, nil
				}
				return cty.SetValEmpty(str), nil, nil
			}
			return cty.UnknownVal(unknownOf), nil, nil
		}
		defer d.Close()
		if throughLink(d, at.Pattern) {
			return cty.UnknownVal(unknownOf), nil, nil // Terraform follows it, possibly to another place.
		}
		paths, e := doublestar.Glob(d.FS(), at.Pattern, doublestar.WithFilesOnly(), doublestar.WithNoFollow())
		if e != nil {
			// Terraform notices a mistake only when it compares a name with that
			// part of the pattern, which is certain for the first character.
			if openClass(at.Pattern) {
				return cty.NilVal, nil, invalid
			}
			return cty.UnknownVal(unknownOf), nil, nil
		}
		var vals []value
		for _, p := range paths {
			info, e := d.Stat(p)
			if e != nil {
				return cty.UnknownVal(unknownOf), nil, nil // A link that is broken or leads outside.
			}
			if info.Mode().IsRegular() {
				vals = append(vals, cty.StringVal(p))
			}
		}
		if len(vals) == 0 {
			return cty.SetValEmpty(str), nil, nil
		}
		return cty.SetVal(vals), nil, nil
	}
	info, e := r.Stat(at.File)
	if os.IsNotExist(e) {
		if at.Name == "fileexists" {
			return cty.False, nil, nil
		}
		return cty.NilVal, nil, invalid
	}
	if e != nil {
		return cty.UnknownVal(unknownOf), nil, nil
	}
	if !info.Mode().IsRegular() {
		return cty.NilVal, nil, invalid
	}
	if at.Name == "fileexists" {
		return cty.True, nil, nil
	}
	if info.Size() > maxFile {
		return cty.UnknownVal(unknownOf), nil, nil
	}
	f, e := r.Open(at.File)
	if e != nil {
		return cty.UnknownVal(unknownOf), nil, nil
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, maxFile+1))
	if e != nil || len(b) > maxFile {
		return cty.UnknownVal(unknownOf), nil, nil
	}
	if at.Name == "templatefile" {
		return cty.NilVal, b, nil
	}
	if at.Name == "file" {
		if !utf8.Valid(b) {
			return cty.NilVal, nil, invalid
		}
		return cty.StringVal(string(b)), nil, nil
	}
	return cty.StringVal(digest(at.Name[4:], b)), nil, nil
}

// throughLink reports whether a pattern can lead through a linked directory.
func throughLink(d *os.Root, pattern string) bool {
	parts := strings.Split(pattern, "/")
	dirs := []string{"."}
	for i, part := range parts {
		if i == len(parts)-1 && part != "**" {
			return false
		}
		if i > 0 {
			dirs, _ = doublestar.Glob(d.FS(), strings.Join(parts[:i], "/"), doublestar.WithNoFollow())
		}
		if part == "**" {
			below, _ := doublestar.Glob(d.FS(), strings.Join(parts[:i+1], "/"), doublestar.WithNoFollow())
			dirs = append(dirs, below...)
		}
		for _, dir := range dirs {
			entries, _ := fs.ReadDir(d.FS(), dir) // A file has none.
			for _, entry := range entries {
				if matches, _ := doublestar.Match(part, entry.Name()); !matches || entry.Type()&fs.ModeSymlink == 0 {
					continue
				}
				if target, err := d.Stat(path.Join(dir, entry.Name())); err != nil || target.IsDir() {
					return true
				}
			}
		}
	}
	return false
}

func files(m map[string]fn, root, dir string, aliases bool, reads *Reads) {
	modulePath := filepath.ToSlash(dir)
	// Avoid constructing a second complete scope unless rendering a template.
	local := make(map[string]fn, 11)
	templateScope := sync.OnceValue(func() map[string]fn {
		scope := maps.Clone(namespacedBase())
		for name, f := range local {
			scope[name] = f
			scope["core::"+name] = f
		}
		return scope
	})
	for _, name := range []string{"file", "filebase64", "filebase64sha256", "filebase64sha512", "filemd5", "filesha1", "filesha256", "filesha512", "fileexists", "templatefile", "templatestring", "fileset"} {
		rt := str
		types := []typ{str}
		switch name {
		case "fileexists":
			rt = boolean
		case "fileset":
			rt = cty.Set(str)
			types = append(types, str)
		case "templatefile", "templatestring":
			if name == "templatefile" {
				// A template consisting solely of an interpolation can
				// return the original value, including objects and tuples.
				rt = dyn
			}
			types = append(types, dyn)
		}
		m[name] = partial(name, fixed(rt, func(a []value) (value, error) {
			file := a[0].AsString()
			if name == "templatestring" {
				// String templates cannot read the filesystem.
				v, err := render(namespacedBase(), []byte(file), a[1])
				if err != nil {
					return cty.NilVal, invalid
				}
				v, err = convert.Convert(v, str)
				if err != nil {
					return cty.NilVal, invalid
				}
				return v, nil
			}
			if file == "" {
				file = "."
			}
			if strings.HasPrefix(file, "~") {
				return cty.UnknownVal(rt), nil // The home directory of whoever runs Terraform.
			}
			if root == "" {
				return cty.UnknownVal(rt), nil
			}
			base := root
			if !filepath.IsLocal(file) {
				// Only this external module gets another filesystem root. Keep
				// the suffix relative so symlinks cannot escape that directory.
				if filepath.IsLocal(dir) || filepath.IsAbs(dir) {
					return cty.UnknownVal(rt), nil
				}
				path := strings.TrimPrefix(filepath.ToSlash(file), "./")
				if strings.TrimRight(path, "/") == modulePath {
					file = "."
				} else if rel, ok := strings.CutPrefix(path, modulePath+"/"); ok && filepath.IsLocal(rel) {
					file = filepath.FromSlash(rel)
				} else {
					return cty.UnknownVal(rt), nil
				}
				base = filepath.Join(root, dir)
			}
			at := Look{Name: name, Base: base, File: file}
			if name == "fileset" {
				at.Pattern = path.Clean(strings.TrimLeft(a[1].AsString(), "/"))
			}
			got := reads.get(at)
			if got.err != nil || got.value != cty.NilVal {
				return got.value, got.err
			}
			return render(templateScope(), got.template, a[1])
		}, types...))
		if aliases {
			m["core::"+name] = m[name]
		}
		if name != "templatefile" && name != "templatestring" {
			local[name] = m[name]
		}
	}
}

func render(m map[string]fn, b []byte, vars value) (value, error) {
	if !(vars.Type().IsObjectType() || vars.Type().IsMapType()) || !utf8.Valid(b) {
		return cty.NilVal, invalid
	}
	bindings := vars.AsValueMap()
	for name := range bindings {
		if !hclsyntax.ValidIdentifier(name) {
			return cty.NilVal, invalid
		}
	}
	expr, ds := hclsyntax.ParseTemplate(b, "template", hcl.InitialPos)
	if ds.HasErrors() {
		return cty.NilVal, invalid
	}
	v, ds := expr.Value(&hcl.EvalContext{Variables: bindings, Functions: m})
	if ds.HasErrors() {
		return cty.NilVal, invalid
	}
	if v.IsNull() {
		return cty.NilVal, invalid
	}
	return v, nil
}
