package analysis

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

const envPrefix = "TF_VAR_"

func (m *module) readEnvironment() {
	if !m.Concrete || m.IgnoreEnvironment {
		return
	}
	for _, entry := range os.Environ() {
		name, raw, _ := strings.Cut(entry, "=")
		key, ok := strings.CutPrefix(name, envPrefix)
		if !ok || m.items["var."+key] == nil {
			continue
		}
		if _, overridden := m.inputs[key]; !overridden {
			if m.environment == nil {
				m.environment = map[string]string{}
			}
			m.environment[key] = raw
		}
	}
}

func (m *module) environmentValue(name, raw string, literal bool, typ cty.Type, r hcl.Range) cty.Value {
	if literal {
		return cty.StringVal(raw)
	}
	e, ds := hclsyntax.ParseExpression([]byte(raw), r.Filename, hcl.InitialPos)
	if !ds.HasErrors() {
		if v, ds := e.Value(nil); !ds.HasErrors() {
			return v
		}
	}
	m.add("TFCK_TYPE", "error", "Invalid HCL expression in "+name, r)
	return cty.UnknownVal(typ)
}

func configName(name string) bool {
	return !strings.HasPrefix(name, ".") && (strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json"))
}

// hasVirtualDir permits new editor buffers before the directory exists.
// Reject any symlinked prefix, even if the leaf is missing.
func (m *module) hasVirtualDir(root, dir string) bool {
	for p := dir; p != "."; p = filepath.Dir(p) {
		st, err := os.Lstat(filepath.Join(root, p))
		if err != nil && !os.IsNotExist(err) || err == nil && !st.IsDir() {
			return false
		}
	}
	for k, b := range m.Files {
		k = filepath.FromSlash(k)
		if filepath.Dir(k) == dir && safeFile(filepath.ToSlash(k)) && configName(filepath.Base(k)) && b != nil {
			return true
		}
	}
	return false
}

func automatic(name string) bool {
	return name == "terraform.tfvars" || name == "terraform.tfvars.json" || strings.HasSuffix(name, ".auto.tfvars") || strings.HasSuffix(name, ".auto.tfvars.json")
}

// Explicit inputs retain argument order and can override automatic files.
// A nil overlay represents removal, distinct from a zero-byte open buffer.
func (o Options) inputPaths() []string {
	if !o.Concrete {
		return o.Vars
	}
	entries, _ := o.withShared().Disk.ReadDir(o.Root)
	names := map[string]bool{}
	for _, f := range entries {
		if f.Type().IsRegular() && automatic(f.Name()) {
			names[f.Name()] = true
		}
	}
	for k, b := range o.Files {
		if filepath.Base(k) != k || !automatic(k) {
			continue
		}
		if b == nil {
			delete(names, k)
		} else {
			names[k] = true
		}
	}
	var paths []string
	for _, name := range []string{"terraform.tfvars", "terraform.tfvars.json"} {
		if names[name] {
			paths = append(paths, name)
			delete(names, name)
		}
	}
	paths = append(paths, sorted(names)...)
	return append(paths, o.Vars...)
}
func (o Options) inputBytes(path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(o.Root, path)
	}
	if o.Files != nil {
		root, _ := filepath.Abs(o.Root)
		abs, _ := filepath.Abs(path)
		if name, err := filepath.Rel(root, abs); err == nil && filepath.IsLocal(name) {
			if b, ok := o.Files[name]; ok {
				if b == nil {
					return nil, os.ErrNotExist
				}
				return b, nil
			}
		}
	}
	return os.ReadFile(path)
}
