package analysis

import (
	"regexp"
	"strings"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	tfaddr "github.com/hashicorp/terraform-registry-address"
	"github.com/zclconf/go-cty/cty"
)

const installedModules = ".terraform/modules/"

// advice identifies findings about style or intent, which only the author of a
// module can act on. The strict profile raises some of them to errors.
func advice(code, level string) bool {
	switch code {
	case "TFCK_APPLY_KEYS":
		return false // The caller's arguments can resolve it.
	case "TFCK_DUPLICATE_KEY", "TFCK_EXTRA":
		return true
	}
	return level == "warning"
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
