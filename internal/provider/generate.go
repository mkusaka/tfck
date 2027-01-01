package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"regexp"
)

type resources map[string]map[string][]Constraint

type catalog struct {
	Version    int               `json:"version"`
	Provenance map[string]origin `json:"provenance,omitempty"`
	Resources  resources         `json:"resources"`
}

type origin struct {
	Provider string `json:"provider"`
	Version  string `json:"version"`
	SHA256   string `json:"sha256"`
}

var (
	addressRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*/[a-zA-Z0-9_-]+/[a-zA-Z0-9_-]+$`)
	versionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?(\+[a-zA-Z0-9.-]+)?$`)
	digestRE  = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func validSource(address, version string) bool {
	return addressRE.MatchString(address) && versionRE.MatchString(version)
}

// GenerateCatalog merges reviewed, provider-version-specific manifests.
// Input order and filenames do not influence the generated document.
func GenerateCatalog(w io.Writer, paths ...string) error {
	if len(paths) == 0 {
		return invalidCatalog
	}
	doc := catalog{Version: 1, Resources: make(resources), Provenance: make(map[string]origin)}
	versions := make(map[string]string)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		var m struct {
			Provider  string    `json:"provider"`
			Version   string    `json:"version"`
			Resources resources `json:"resources"`
		}
		if err != nil || decodeStrict(data, &m) != nil || !validSource(m.Provider, m.Version) || len(m.Resources) == 0 {
			return invalidCatalog
		}
		if v, ok := versions[m.Provider]; ok && v != m.Version {
			return invalidCatalog
		}
		versions[m.Provider] = m.Version
		digest := sha256.Sum256(data)
		src := origin{m.Provider, m.Version, hex.EncodeToString(digest[:])}
		for name, group := range m.Resources {
			if _, exists := doc.Resources[name]; exists || len(group) == 0 {
				return invalidCatalog
			}
			doc.Resources[name] = group
			doc.Provenance[name] = src
		}
	}
	if err := doc.validate(); err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

// Provenance reports the manifest's asserted provider and version.
// It does not attest to the executable or to the schema snapshot.
func (r *Registry) Provenance(name string) (provider string, version string, ok bool) {
	p, ok := r.provenance[qualifiedResource(name)]
	return p.Provider, p.Version, ok
}
