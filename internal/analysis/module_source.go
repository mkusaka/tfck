package analysis

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	tfaddr "github.com/hashicorp/terraform-registry-address"
	"github.com/mkusaka/tfck/internal/builtin"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

// Terraform installs into the first directory, tfck init into the second.
const (
	installedModules    = ".terraform/modules/"
	ownInstalledModules = provider.OwnDataDir + "/modules/"
)

func inInstalledModule(name string) bool {
	return strings.HasPrefix(name, installedModules) || strings.HasPrefix(name, ownInstalledModules)
}

// installedDir finds the directory of a module call that matches the installed
// source and version, relative to the root.
func (m *module) installedDir(key, source string, version *hcl.Attribute) string {
	for _, entry := range m.Disk.installed(m.Root) {
		if entry.Key == key && installedSource(entry.Source) == installedSource(source) && installedVersion(version, entry.Version) &&
			filepath.IsLocal(entry.Dir) && safeFile(filepath.ToSlash(entry.Dir)) {
			return filepath.FromSlash(entry.Dir)
		}
	}
	return ""
}

type installedModule struct{ Key, Dir, Source, Version string }

// installed lists the modules in the manifests of a root, those of terraform
// init before tfck's own.
func (d *Disk) installed(dir string) []installedModule {
	modules, err := once(&d.shared().manifests, dir, func() (out []installedModule, err error) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		for _, dir := range []string{installedModules, ownInstalledModules} {
			var manifest struct{ Modules []installedModule }
			data, _ := root.ReadFile(dir + "modules.json")
			if json.Unmarshal(data, &manifest) == nil {
				out = append(out, manifest.Modules...)
			}
		}
		return out, nil
	})
	d.note(builtin.Look{Name: lookModules, File: dir}, outcome(err, fmt.Appendf(nil, "%q", modules)))
	return modules
}

// advice identifies findings about style or intent, which only the author of a
// module can act on. The strict profile raises some of them to errors.
func advice(code, level string) bool {
	switch code {
	case "TFCK_APPLY_KEYS":
		return false // The caller's arguments can resolve it.
	case "TFCK_DUPLICATE_KEY", "TFCK_EXTRA":
		return true
	}
	return level == "warning" || level == "info"
}

var githubSource = regexp.MustCompile(`^github\.com/([^/?]+)/([^/?]+?)(?:\.git)?(/[^?]*)?(\?.*)?$`)

// installedSource returns the form that Terraform records in its module
// manifest: registry addresses gain a host and GitHub shorthands become Git URLs.
func installedSource(source string) string {
	if m := githubSource.FindStringSubmatch(source); m != nil && (m[3] == "" || strings.HasPrefix(m[3], "//")) {
		return "git::https://github.com/" + m[1] + "/" + m[2] + ".git" + m[3] + m[4]
	}
	if addr, err := tfaddr.ParseModuleSource(source); err == nil {
		return addr.String()
	}
	return source
}

// installedVersion reports whether an installed module still satisfies the
// call. A stale installation must not produce findings about the wrong code.
func installedVersion(attr *hcl.Attribute, installed string) bool {
	if attr == nil {
		return true
	}
	v, _ := attr.Expr.Value(nil)
	if !v.IsKnown() || v.IsNull() || v.Type() != cty.String {
		return false
	}
	constraint, err := version.NewConstraint(v.AsString())
	if err != nil {
		return false
	}
	got, err := version.NewVersion(installed)
	return err == nil && constraint.Check(got)
}
