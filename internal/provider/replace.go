package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	replacementFormat   = 1
	maxReplacementsFile = 16 << 20
	publicRegistry      = "registry.terraform.io"
)

type replacementFile struct {
	Address, Version string
	Format           int
	Types            map[string][]string
}

func replacementPath(address, version string) string {
	dir := schemaCacheDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "replacements", fmt.Sprintf("%x.json", sha256.Sum256(fmt.Appendf(nil, "%d %s %s", replacementFormat, address, version))))
}

func readReplacements(address, version string) map[string][]string {
	f, err := os.Open(replacementPath(address, version))
	if err != nil {
		return nil
	}
	defer f.Close()
	var got replacementFile
	if json.NewDecoder(io.LimitReader(f, maxReplacementsFile)).Decode(&got) != nil || got.Address != address || got.Version != version || got.Format != replacementFormat {
		return nil
	}
	return got.Types
}

// Replacements lists the arguments whose change replaces a resource, by
// ResourceKey. It covers the locked providers whose source was read earlier.
func Replacements(ctx context.Context, root string) map[string][]string {
	locked, _, err := readLockedProviders(ctx, root)
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, p := range locked {
		for typ, names := range readReplacements(p.address, p.version) {
			out[ResourceKey(p.address, typ)] = names
		}
	}
	return out
}

// ReadProviderSources downloads the source of each locked provider at its
// locked version and records which arguments replace a resource. It needs the
// cached schemas. The source is parsed, never built or run.
func ReadProviderSources(ctx context.Context, root string, log io.Writer) error {
	locked, _, err := readLockedProviders(ctx, root)
	if err != nil {
		return err
	}
	view, done := (&Registry{types: map[string]*block{}}).WithCachedSchemas(ctx, root)
	defer done()
	for _, p := range locked {
		name := p.address + " " + p.version
		if readReplacements(p.address, p.version) != nil {
			fmt.Fprintln(log, "Provider source already read:", name)
			continue
		}
		types, err := readProviderSource(ctx, view, p)
		if err == nil {
			err = writeReplacements(p, types)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			fmt.Fprintf(log, "Provider source unavailable: %s: %v\n", name, err)
			continue
		}
		fmt.Fprintf(log, "Read provider source: %s, %d resource types\n", name, len(types))
	}
	return nil
}

func writeReplacements(p lockedProvider, types map[string][]string) error {
	path := replacementPath(p.address, p.version)
	data, err := json.Marshal(replacementFile{p.address, p.version, replacementFormat, types})
	if err != nil || path == "" || os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return errSchemaCacheWrite
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".source-*")
	if err != nil {
		return errSchemaCacheWrite
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if errors.Join(err, f.Close()) != nil || os.Rename(f.Name(), path) != nil {
		return errSchemaCacheWrite
	}
	return nil
}

// Only names that are safe in a URL path.
var (
	sourceRepository = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9-]+)/([A-Za-z0-9._-]+?)(?:\.git)?/?$`)
	sourceTag        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
)

func readProviderSource(ctx context.Context, view *Registry, p lockedProvider) (map[string][]string, error) {
	path, public := strings.CutPrefix(p.address, publicRegistry+"/")
	if !public {
		return nil, errors.New("only providers of the public registry are supported")
	}
	arguments := map[string][]string{}
	if archive := view.cached.archive(p.address); archive != nil {
		for typ := range archive.types {
			if strings.ContainsAny(typ, ".@") {
				continue
			}
			if b := view.schema(ResourceKey(p.address, typ)); b != nil {
				arguments[typ] = []string{}
				for name, f := range b.fields {
					if !f.readOnly {
						arguments[typ] = append(arguments[typ], name)
					}
				}
			}
		}
	}
	if len(arguments) == 0 {
		return nil, errors.New("no cached schema")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	info, err := download(ctx, "https://"+publicRegistry+"/v1/providers/"+path+"/"+p.version)
	if err != nil {
		return nil, err
	}
	defer info.Close()
	var release struct{ Source, Tag string }
	if json.NewDecoder(io.LimitReader(info, maxReplacementsFile)).Decode(&release) != nil {
		return nil, errors.New("unexpected registry response")
	}
	repository := sourceRepository.FindStringSubmatch(release.Source)
	if repository == nil || !sourceTag.MatchString(release.Tag) {
		return nil, errors.New("its source is not a tagged GitHub release")
	}
	archive, err := download(ctx, "https://codeload.github.com/"+repository[1]+"/"+repository[2]+"/tar.gz/refs/tags/"+release.Tag)
	if err != nil {
		return nil, err
	}
	defer archive.Close()
	return replacingArguments(ctx, archive, arguments)
}

func download(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("invalid address")
	}
	req.Header.Set("User-Agent", "tfck")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errors.New("download failed")
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("download failed with status %d", res.StatusCode)
	}
	return res.Body, nil
}
