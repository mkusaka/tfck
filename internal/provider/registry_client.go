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

// endpoint finds an API of a registry host, and the path of a package in it.
func endpoint(ctx context.Context, host, service, name string) (string, error) {
	discovery := "https://" + host + "/.well-known/terraform.json"
	var services map[string]any
	if err := getJSON(ctx, discovery, &services); err != nil {
		return "", err
	}
	base, _ := services[service].(string)
	if base == "" {
		return "", errors.New(host + " has no such registry")
	}
	base, err := resolve(discovery, strings.TrimSuffix(base, "/")+"/")
	return base + name, err
}

func providerEndpoint(ctx context.Context, address string) (string, error) {
	host, name, _ := strings.Cut(address, "/")
	return endpoint(ctx, host, "providers.v1", name)
}

// FindRelease selects the newest version that a constraint permits, or the
// newest of all. An exact version needs no request.
func FindRelease(ctx context.Context, address, constraint string) (Release, error) {
	if exactVersion.MatchString(constraint) {
		return Release{address, constraint}, nil
	}
	api, err := providerEndpoint(ctx, address)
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
	var here []string
	for _, v := range list.Versions {
		if slices.ContainsFunc(v.Platforms, func(p struct{ OS, Arch string }) bool { return p.OS == runtime.GOOS && p.Arch == runtime.GOARCH }) {
			here = append(here, v.Version)
		}
	}
	best, err := newest(here, constraint)
	return Release{address, best}, err
}

func cmpOr(text, fallback string) string {
	if text == "" {
		return fallback
	}
	return text
}

// packageInfo is what a registry says about the package for this platform.
type packageInfo struct {
	about      string
	Shasum     string
	URL        string `json:"download_url"`
	ShasumsURL string `json:"shasums_url"`
}

func (p Release) describe(ctx context.Context, api string) (packageInfo, error) {
	d := packageInfo{about: api + "/" + p.Version + "/download/" + runtime.GOOS + "/" + runtime.GOARCH}
	err := getJSON(ctx, d.about, &d)
	d.Shasum = strings.ToLower(d.Shasum)
	return d, err
}

// CacheSchemas makes sure that the schemas of a release are cached, and returns
// the hash of its package. It downloads the package if they are not, compares
// it with the checksum in the registry, and starts it once.
func (p Release) CacheSchemas(ctx context.Context) (hash string, err error) {
	if hash, ok := CachedRelease(p.Address, p.Version); ok {
		return hash, nil
	}
	dir, err := os.MkdirTemp("", "tfck-provider-")
	if err != nil {
		return "", errors.New("cannot create a temporary directory")
	}
	defer os.RemoveAll(dir)
	hash, binary, err := p.fetch(ctx, filepath.Join(dir, "package"))
	if err != nil {
		return "", err
	}
	reg := &Registry{types: map[string]*block{}}
	_, failures := reg.attach(ctx, []providerBinary{{path: binary, address: p.Address, version: p.Version, verifiedHash: hash}})
	reg.Close()
	return hash, failures[0]
}

// fetch unpacks the package of a release into a directory.
func (p Release) fetch(ctx context.Context, dir string) (hash, binary string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	api, err := providerEndpoint(ctx, p.Address)
	if err != nil {
		return "", "", err
	}
	found, err := p.describe(ctx, api)
	if err != nil {
		return "", "", err
	}
	link, err := resolve(found.about, found.URL)
	if err != nil {
		return "", "", err
	}
	f, err := os.CreateTemp("", "tfck-package-*.zip")
	if err != nil {
		return "", "", errors.New("cannot write the provider package")
	}
	defer os.Remove(f.Name())
	if err := errors.Join(fetchPackage(ctx, link, f, found.Shasum), f.Close()); err != nil {
		return "", "", err
	}
	if hash, err = dirhash.HashZip(f.Name(), dirhash.Hash1); err != nil {
		return "", "", errors.New("invalid provider package")
	}
	binary, err = unpackProvider(f.Name(), dir, path.Base(p.Address))
	return hash, binary, err
}

func fetchPackage(ctx context.Context, link string, to io.Writer, shasum string) error {
	body, err := download(ctx, link)
	if err != nil {
		return err
	}
	defer body.Close()
	digest := sha256.New()
	if _, err := io.Copy(io.MultiWriter(to, digest), io.LimitReader(body, maxPackage)); err != nil {
		return errors.New("download failed")
	}
	if got := hex.EncodeToString(digest.Sum(nil)); got != shasum {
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
