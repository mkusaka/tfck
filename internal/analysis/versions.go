package analysis

import (
	"fmt"
	"math"
	"strings"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
)

type versionRequirement struct {
	text        string
	constraints version.Constraints
	at          hcl.Range
}

// checkProviderVersions finds requirements that terraform init cannot satisfy:
// a locked version outside a constraint, or constraints of several modules
// without a common version.
func (m *module) checkProviderVersions(pins map[string]string) {
	required := map[string][]versionRequirement{}
	seen := map[hcl.Range]bool{}
	var visit func(*module)
	visit = func(m *module) {
		for address, reqs := range m.providerVersions {
			for _, r := range reqs {
				if !seen[r.at] {
					seen[r.at] = true
					required[address] = append(required[address], r)
				}
			}
		}
		for _, name := range sorted(m.calls) {
			for _, child := range m.calls[name].instances {
				visit(child)
			}
		}
	}
	visit(m)
	address := m.address
	m.address = ""
	defer func() { m.address = address }()
	for _, address := range sorted(required) {
		reqs := required[address]
		name := strings.TrimPrefix(address, "registry.terraform.io/")
		if locked, err := version.NewSemver(pins[address]); err == nil && locked.Prerelease() == "" {
			for _, r := range reqs {
				if !r.constraints.Check(locked) {
					m.addDetails(provider.Details{Expected: r.text, Actual: locked.String()}, "TFCK_VERSION", "error",
						"The lockfile selects a version of "+name+" that this constraint does not allow. Run terraform init -upgrade.", r.at)
				}
			}
			continue
		}
		// Report the first requirement that conflicts with those before it.
		for i, r := range reqs {
			if satisfiable(reqs[:i+1]) {
				continue
			}
			other := reqs[0]
			for _, candidate := range reqs[:i] {
				if !satisfiable([]versionRequirement{candidate, r}) {
					other = candidate
					break
				}
			}
			m.addDetails(provider.Details{Expected: other.text, Actual: r.text}, "TFCK_VERSION", "error",
				"No version of "+name+" satisfies every module", r.at, other.at)
			break
		}
	}
}

// satisfiable tests every version that can be the smallest solution: zero, the
// operands, and as many patch releases above each as there are exclusions.
func satisfiable(reqs []versionRequirement) bool {
	var operands []*version.Version
	exclusions := 0
	for _, r := range reqs {
		for _, c := range r.constraints {
			text := strings.TrimSpace(c.String())
			if strings.HasPrefix(text, "!=") {
				exclusions++
			}
			v, err := version.NewVersion(strings.TrimLeft(text, "=!<>~ "))
			if err != nil || v.Prerelease() != "" {
				return true // Prereleases follow other rules. Do not guess.
			}
			operands = append(operands, v)
		}
	}
	allowed := func(v *version.Version) bool {
		for _, r := range reqs {
			if !r.constraints.Check(v) {
				return false
			}
		}
		return true
	}
	for _, v := range append(operands, version.Must(version.NewVersion("0.0.0"))) {
		s := v.Segments()
		for patch := range exclusions + 2 {
			if s[2] > math.MaxInt-patch {
				break // There is no greater version.
			}
			if allowed(version.Must(version.NewVersion(fmt.Sprintf("%d.%d.%d", s[0], s[1], s[2]+patch)))) {
				return true
			}
		}
	}
	return false
}
