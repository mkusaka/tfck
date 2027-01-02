package provider

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/go-version"
	"golang.org/x/mod/sumdb/dirhash"
)

// This client speaks the provider registry protocol, without credentials:
// https://developer.hashicorp.com/terraform/internals/provider-registry-protocol

const maxPackage = 2 << 30

var exactVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)

// Release is one version of a provider in its registry.
type Release struct{ Address, Version string }

func getJSON(ctx context.Context, address string, into any) error {
	body, err := download(ctx, address)
	if err != nil {
		return err
	}
	defer body.Close()
	if json.NewDecoder(io.LimitReader(body, maxReplacementsFile)).Decode(into) != nil {
		return errors.New("unexpected registry response")
	}
	return nil
}

// resolve reads a link relative to the document that has it. Only HTTPS can
// prove where a package comes from.
func resolve(base, link string) (string, error) {
	from, err := url.Parse(base)
	if err != nil {
		return "", errors.New("unexpected registry response")
	}
	to, err := from.Parse(link)
	if err != nil || to.Scheme != "https" {
		return "", errors.New("unexpected registry response")
	}
	return to.String(), nil
}

// endpoint finds the provider API of the host in an address.
func endpoint(ctx context.Context, address string) (string, error) {
	host, name, _ := strings.Cut(address, "/")
	discovery := "https://" + host + "/.well-known/terraform.json"
	var services struct {
		Providers string `json:"providers.v1"`
	}
	if err := getJSON(ctx, discovery, &services); err != nil {
		return "", err
	}
	if services.Providers == "" {
		return "", errors.New(host + " has no provider registry")
	}
	base, err := resolve(discovery, strings.TrimSuffix(services.Providers, "/")+"/")
	return base + name, err
}

// FindRelease selects the newest version that a constraint permits, or the
// newest of all. An exact version needs no request.
func FindRelease(ctx context.Context, address, constraint string) (Release, error) {
	if exactVersion.MatchString(constraint) {
		return Release{address, constraint}, nil
	}
	permitted, err := version.NewConstraint(cmpOr(constraint, ">= 0"))
	if err != nil {
		return Release{}, errors.New("invalid version")
	}
	api, err := endpoint(ctx, address)
	if err != nil {
		return Release{}, err
	}
	var list struct {
		Versions []struct {
			Version   string
			Platforms []struct{ OS, Arch string }
		}
	}
	if err := getJSON(ctx, api+"/versions", &list); err != nil {
		return Release{}, err
	}
	var best *version.Version
	for _, v := range list.Versions {
		parsed, err := version.NewVersion(v.Version)
		here := slices.ContainsFunc(v.Platforms, func(p struct{ OS, Arch string }) bool { return p.OS == runtime.GOOS && p.Arch == runtime.GOARCH })
		if err == nil && here && parsed.Prerelease() == "" && exactVersion.MatchString(v.Version) && permitted.Check(parsed) && (best == nil || parsed.GreaterThan(best)) {
			best = parsed
		}
	}
	if best == nil {
		return Release{}, errors.New("no version for this platform matches")
	}
	return Release{address, best.String()}, nil
}

func cmpOr(text, fallback string) string {
	if text == "" {
		return fallback
	}
	return text
}

// CacheSchemas makes sure that the schemas of a release are cached, and returns
// the hash of its package. It downloads the package if they are not, compares
// it with the checksum in the registry, and starts it once.
func (p Release) CacheSchemas(ctx context.Context) (hash string, err error) {
	if hash, ok := CachedRelease(p.Address, p.Version); ok {
		return hash, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	api, err := endpoint(ctx, p.Address)
	if err != nil {
		return "", err
	}
	about := api + "/" + p.Version + "/download/" + runtime.GOOS + "/" + runtime.GOARCH
	var found struct {
		Shasum string
		URL    string `json:"download_url"`
	}
	if err := getJSON(ctx, about, &found); err != nil {
		return "", err
	}
	link, err := resolve(about, found.URL)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "tfck-provider-")
	if err != nil {
		return "", errors.New("cannot create a temporary directory")
	}
	defer os.RemoveAll(dir)
	archive := filepath.Join(dir, "package.zip")
	if err := fetchPackage(ctx, link, archive, found.Shasum); err != nil {
		return "", err
	}
	if hash, err = dirhash.HashZip(archive, dirhash.Hash1); err != nil {
		return "", errors.New("invalid provider package")
	}
	binary, err := unpackProvider(archive, filepath.Join(dir, "package"), path.Base(p.Address))
	if err != nil {
		return "", err
	}
	reg := &Registry{types: map[string]*block{}}
	_, failures := reg.attach(ctx, []providerBinary{{path: binary, address: p.Address, version: p.Version, verifiedHash: hash}})
	reg.Close()
	return hash, failures[0]
}

func fetchPackage(ctx context.Context, link, to, shasum string) error {
	body, err := download(ctx, link)
	if err != nil {
		return err
	}
	defer body.Close()
	f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errors.New("cannot write the provider package")
	}
	digest := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, digest), io.LimitReader(body, maxPackage))
	if errors.Join(err, f.Close()) != nil {
		return errors.New("download failed")
	}
	if got := hex.EncodeToString(digest.Sum(nil)); !strings.EqualFold(got, shasum) {
		return errors.New("the provider package does not match its checksum in the registry")
	}
	return nil
}

// unpackProvider writes the files of a package and returns its executable.
func unpackProvider(archive, dir, name string) (string, error) {
	invalid := errors.New("invalid provider package")
	z, err := zip.OpenReader(archive)
	if err != nil {
		return "", invalid
	}
	defer func() { _ = z.Close() }()
	var total int64
	binary := ""
	for _, entry := range z.File {
		if entry.Mode().IsDir() {
			continue
		}
		// Hash1 has covered the names, so that the parts of this package match.
		if !entry.Mode().IsRegular() || !filepath.IsLocal(filepath.FromSlash(entry.Name)) {
			return "", invalid
		}
		to := filepath.Join(dir, filepath.FromSlash(entry.Name))
		n, err := unpackFile(entry, to, maxPackage-total)
		if total += n; err != nil {
			return "", invalid
		}
		if base := "terraform-provider-" + name; !strings.Contains(entry.Name, "/") && (strings.HasPrefix(entry.Name, base+"_") || strings.TrimSuffix(entry.Name, ".exe") == base) {
			if binary != "" {
				return "", invalid
			}
			binary = to
		}
	}
	if binary == "" {
		return "", invalid
	}
	return binary, nil
}

func unpackFile(entry *zip.File, to string, limit int64) (int64, error) {
	from, err := entry.Open()
	if err != nil {
		return 0, err
	}
	defer from.Close()
	return writeLimited(to, from, limit, 0o700)
}

func writeLimited(to string, from io.Reader, limit int64, mode os.FileMode) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, io.LimitReader(from, limit+1))
	if err == nil && n > limit {
		err = errors.New("too large")
	}
	return n, errors.Join(err, f.Close())
}

// Documentation writes the pages that the registry shows for a release to a
// directory, from the tagged source, and returns their names.
func (p Release) Documentation(ctx context.Context, dir string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	archive, err := sourceArchive(ctx, p.Address, p.Version)
	if err != nil {
		return nil, err
	}
	defer archive.Close()
	return unpackPages(archive, dir)
}

func unpackPages(archive io.Reader, dir string) ([]string, error) {
	z, err := gzip.NewReader(archive)
	if err != nil {
		return nil, errors.New("invalid source archive")
	}
	pages := map[string][]string{} // By the directory in the repository.
	left := int64(maxPackage)
	for t := tar.NewReader(z); ; {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("invalid source archive")
		}
		_, name, _ := strings.Cut(h.Name, "/") // Below a directory for the tag.
		if h.Typeflag != tar.TypeReg || !strings.HasSuffix(name, ".md") && !strings.HasSuffix(name, ".markdown") || !filepath.IsLocal(filepath.FromSlash(name)) {
			continue
		}
		for _, top := range []string{"website/docs/", "docs/"} {
			if !strings.HasPrefix(name, top) || strings.HasPrefix(name, top+"cdktf/") {
				continue
			}
			text, err := io.ReadAll(io.LimitReader(t, min(left, 16<<20)))
			if err != nil {
				return nil, errors.New("invalid source archive")
			}
			left -= int64(len(text))
			if _, err := writeLimited(filepath.Join(dir, filepath.FromSlash(name)), bytes.NewReader(text), int64(len(text)), 0o600); err != nil {
				return nil, errors.New("cannot write the documentation")
			}
			pages[top] = append(pages[top], name)
		}
	}
	// Where both exist, docs is for contributors.
	for _, top := range []string{"website/docs/", "docs/"} {
		if len(pages[top]) > 0 {
			return pages[top], nil
		}
	}
	return nil, errors.New("its source has no documentation")
}

// sourceArchive downloads the source of a release.
func sourceArchive(ctx context.Context, address, release string) (io.ReadCloser, error) {
	name, public := strings.CutPrefix(address, publicRegistry+"/")
	if !public {
		return nil, errors.New("only providers of the public registry are supported")
	}
	var found struct{ Source, Tag string }
	if err := getJSON(ctx, "https://"+publicRegistry+"/v1/providers/"+name+"/"+release, &found); err != nil {
		return nil, err
	}
	repository := sourceRepository.FindStringSubmatch(found.Source)
	if repository == nil || !sourceTag.MatchString(found.Tag) {
		return nil, errors.New("its source is not a tagged GitHub release")
	}
	return download(ctx, fmt.Sprintf("https://codeload.github.com/%s/%s/tar.gz/refs/tags/%s", repository[1], repository[2], found.Tag))
}
