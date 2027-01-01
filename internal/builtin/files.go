package builtin

import (
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
)

const maxFile = 4 << 20

func files(m map[string]fn, root, dir string, aliases bool) {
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
		m[name] = fixed(rt, func(a []value) (value, error) {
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
			r, e := os.OpenRoot(base)
			if e != nil {
				return cty.UnknownVal(rt), nil
			}
			defer r.Close()
			if name == "fileset" {
				d, e := r.OpenRoot(file)
				if e != nil {
					// Globbing below an absent directory or a regular file
					// has no matches. Preserve unknown on access errors.
					info, statErr := r.Stat(file)
					if os.IsNotExist(statErr) || (statErr == nil && info.Mode().IsRegular()) {
						return cty.SetValEmpty(str), nil
					}
					return cty.UnknownVal(rt), nil
				}
				defer d.Close()
				paths, e := doublestar.Glob(d.FS(), strings.TrimLeft(a[1].AsString(), "/"), doublestar.WithFilesOnly(), doublestar.WithNoFollow())
				if e != nil {
					return cty.NilVal, invalid
				}
				var vals []value
				for _, p := range paths {
					info, e := d.Stat(p)
					if e != nil {
						return cty.UnknownVal(rt), nil // A link that is broken or leads outside.
					}
					if info.Mode().IsRegular() {
						vals = append(vals, cty.StringVal(p))
					}
				}
				if len(vals) == 0 {
					return cty.SetValEmpty(str), nil
				}
				return cty.SetVal(vals), nil
			}
			info, e := r.Stat(file)
			if os.IsNotExist(e) {
				if name == "fileexists" {
					return cty.False, nil
				}
				return cty.NilVal, invalid
			}
			if e != nil {
				return cty.UnknownVal(rt), nil
			}
			if !info.Mode().IsRegular() {
				return cty.NilVal, invalid
			}
			if name == "fileexists" {
				return cty.True, nil
			}
			if info.Size() > maxFile {
				return cty.UnknownVal(rt), nil
			}
			f, e := r.Open(file)
			if e != nil {
				return cty.UnknownVal(rt), nil
			}
			defer f.Close()
			b, e := io.ReadAll(io.LimitReader(f, maxFile+1))
			if e != nil || len(b) > maxFile {
				return cty.UnknownVal(rt), nil
			}
			if name == "templatefile" {
				return render(templateScope(), b, a[1])
			}
			if name == "file" {
				if !utf8.Valid(b) {
					return cty.NilVal, invalid
				}
				return cty.StringVal(string(b)), nil
			}
			return cty.StringVal(digest(name[4:], b)), nil
		}, types...)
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
