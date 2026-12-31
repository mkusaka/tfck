package analysis

import (
	"path/filepath"
	"slices"
	"strings"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	tfaddr "github.com/hashicorp/terraform-registry-address"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

var backendTypes = []string{"azurerm", "consul", "cos", "gcs", "http", "inmem", "kubernetes", "local", "oci", "oss", "pg", "remote", "s3"}

// terraformSettings checks what terraform init rejects in a terraform block.
func (m *module) terraformSettings(attrs hcl.Attributes, blocks hcl.Blocks) {
	if a := attrs["required_version"]; a != nil {
		if v, ds := a.Expr.Value(nil); !ds.HasErrors() && v.Type() == cty.String && v.IsKnown() && !v.IsNull() {
			if _, err := version.NewConstraint(v.AsString()); err != nil {
				m.add("TFCK_META", "error", "Invalid version constraint", a.Expr.Range())
			}
		}
	}
	if a := attrs["experiments"]; a != nil {
		m.add("TFCK_META", "error", "Released versions of Terraform do not accept experiments", a.Expr.Range())
	}
	if a := attrs["language"]; a != nil {
		if word := hcl.ExprAsKeyword(a.Expr); word != "" && word != "TF2021" {
			m.addDetails(provider.Details{Expected: "TF2021", Actual: word}, "TFCK_META", "error", "Unsupported language edition", a.Expr.Range())
		}
	}
	for _, b := range blocks {
		if b.Type != "backend" || len(b.Labels) != 1 {
			continue
		}
		if !slices.Contains(backendTypes, b.Labels[0]) {
			m.addDetails(provider.Details{Suggestion: closestName(b.Labels[0], backendTypes)}, "TFCK_META", "error", "Unsupported backend type", b.LabelRanges[0])
		}
		for _, a := range attributes(b.Body) {
			for _, tr := range a.Expr.Variables() {
				// A const variable can be known when the backend is configured.
				if d := m.items[referenceKey(tr)]; tr.RootName() == "var" && (d == nil || d.block == nil || attributes(d.block.Body)["const"] != nil) {
					continue
				}
				if root := tr.RootName(); root == "var" || root == "data" || root == "module" || root == "each" || root == "count" {
					m.add("TFCK_META", "error", "A backend configuration cannot refer to this object", tr.SourceRange())
				}
			}
		}
	}
}

// duplicateProviders reports two configurations for one provider address.
func (m *module) duplicateProviders() {
	seen := map[string]hcl.Range{}
	for _, b := range m.providerConfigs {
		key := configurationRef(b)
		if prev, ok := seen[key]; ok && key != "" {
			m.add("TFCK_DUPLICATE", "error", "Duplicate provider configuration", b.DefRange, prev)
		}
		seen[key] = b.DefRange
	}
}

// constantSource reports inputs that are not known when modules are installed.
func (m *module) constantSource(a *hcl.Attribute) {
	for _, tr := range a.Expr.Variables() {
		d := m.items[referenceKey(tr)]
		if tr.RootName() == "var" && d != nil && d.block != nil && attributes(d.block.Body)["const"] == nil {
			m.add("TFCK_META", "error", "A module source or version can only refer to variables with const = true", tr.SourceRange())
		}
	}
}

// moduleSource checks a literal source address. Anything that a downloader
// could understand is accepted.
func (m *module) moduleSource(source string, a, version *hcl.Attribute) {
	if strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../") {
		return
	}
	_, err := tfaddr.ParseModuleSource(source)
	if err == nil {
		return
	}
	remote := filepath.IsAbs(source) || strings.ContainsAny(source, ":@\\")
	for _, host := range []string{"github.com/", "gitlab.com/", "bitbucket.org/"} {
		remote = remote || strings.HasPrefix(source, host)
	}
	for _, part := range []string{"amazonaws.com/", "googleapis.com/", "amazonaws.com.cn/"} {
		remote = remote || strings.Contains(source, part)
	}
	switch {
	case !remote:
		details := provider.Details{Expected: "./path, NAMESPACE/NAME/PROVIDER or a URL"}
		if !strings.Contains(source, " ") && strings.Contains(source, "/") {
			details.Suggestion = "./" + strings.TrimPrefix(source, "/")
		}
		m.addDetails(details, "TFCK_META", "error", "Invalid module source address", a.Expr.Range())
	case version != nil:
		m.add("TFCK_META", "error", "Only a module from a registry can specify version", version.Expr.Range())
	}
}

// checkBuiltins reports references to built-in objects that do not exist
// here. try and can hide them from evaluation, but Terraform rejects them.
func (m *module) checkBuiltins(variables []hcl.Traversal, vars bindings) {
	for _, tr := range variables {
		root := tr.RootName()
		if _, scoped := vars[root]; scoped {
			continue
		}
		message := ""
		switch root {
		case "each", "count", "self":
			message = root + " is not available here"
		case "path", "terraform":
			names := []string{"cwd", "module", "root"}
			if root == "terraform" {
				names = []string{"applying", "workspace"}
			}
			if len(tr) < 2 || !slices.Contains(names, traversalName(tr[1])) {
				message = "Unsupported attribute of " + root
			}
		}
		if message != "" {
			m.add("TFCK_REFERENCE", "error", message+". try and can cannot catch this", tr.SourceRange())
		}
	}
}

// checkUnused runs only when a rule file enables it.
func (m *module) checkUnused() {
	if level := m.Rules["TFCK_UNUSED"]; level == "" || level == "off" {
		return
	}
	used := map[string]bool{}
	for _, name := range sorted(m.sources) {
		if filepath.Dir(filepath.FromSlash(name)) != "." || !configName(name) {
			continue
		}
		if strings.HasSuffix(name, ".json") {
			return // Their references are not listed here.
		}
		f := m.parse(name, m.sources[name]).file
		if f == nil {
			return
		}
		for _, b := range f.Body.(*hclsyntax.Body).Blocks {
			own := ""
			if b.Type == "variable" && len(b.Labels) == 1 {
				own = "var." + b.Labels[0]
			}
			_ = hclsyntax.VisitAll(b, func(n hclsyntax.Node) hcl.Diagnostics {
				if x, ok := n.(*hclsyntax.ScopeTraversalExpr); ok {
					if key := referenceKey(x.Traversal); key != own {
						used[key] = true
					} else if key == "" {
						used[x.Traversal.RootName()] = true
					}
				}
				return nil
			})
		}
	}
	for _, key := range sorted(m.items) {
		root, _, _ := strings.Cut(key, ".")
		if d := m.items[key]; (root == "var" || root == "local" || root == "data") && !used[key] && !used[root] {
			m.add("TFCK_UNUSED", "warning", key+" is never used", d.pos)
		}
	}
}
