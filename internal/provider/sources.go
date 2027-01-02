package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mkusaka/tfck/internal/provider/source"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	replacementFormat   = 38
	maxReplacementsFile = 16 << 20
	publicRegistry      = "registry.terraform.io"
)

type replacementFile struct {
	Address, Version string
	Format           int
	Types            map[string]source.Facts
	// Partial marks missing lists of values, which a later run can add.
	Partial bool
}

func replacementPath(address, version string) string {
	dir := schemaCacheDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "replacements", fmt.Sprintf("%x.json", sha256.Sum256(fmt.Appendf(nil, "%d %s %s", replacementFormat, address, version))))
}

// Roots of one repository share providers, so a run decodes each file once.
var decodedReplacements sync.Map

func readReplacements(address, version string) (types map[string]source.Facts, partial bool) {
	path := replacementPath(address, version)
	info, err := os.Stat(path)
	if err != nil {
		return nil, false
	}
	type key struct {
		path     string
		size     int64
		modified time.Time
	}
	id := key{path, info.Size(), info.ModTime()}
	if known, ok := decodedReplacements.Load(id); ok {
		file := known.(replacementFile)
		return file.Types, file.Partial
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	var got replacementFile
	if json.NewDecoder(io.LimitReader(f, maxReplacementsFile)).Decode(&got) != nil || got.Address != address || got.Version != version || got.Format != replacementFormat {
		return nil, false
	}
	decodedReplacements.Store(id, got)
	return got.Types, got.Partial
}

// SourceFacts holds what the sources of the locked providers say.
type SourceFacts struct {
	Versions map[string]string       // Locked versions by source address.
	Types    map[string]source.Facts // By ResourceKey.
}

// LockedSourceFacts returns facts about the providers that the lockfile of a
// root selects, if their source was read earlier.
func LockedSourceFacts(ctx context.Context, root string) SourceFacts {
	out := SourceFacts{map[string]string{}, map[string]source.Facts{}}
	locked, _, err := readLockedProviders(ctx, root)
	if err != nil {
		return out
	}
	for _, p := range locked {
		types, _ := readReplacements(p.address, p.version)
		if types == nil {
			continue
		}
		out.Versions[p.address] = p.version
		for typ, facts := range types {
			out.Types[ResourceKey(p.address, typ)] = facts
		}
	}
	return out
}

// ReadProviderSources downloads the source of each locked provider at its
// locked version and records which arguments replace a resource and what their
// defaults are. With a base directory it also reads the versions locked there.
// It needs the cached schemas of the root. The source is parsed, never built or
// run.
func ReadProviderSources(ctx context.Context, root, base string, log io.Writer) error {
	locked, _, err := readLockedProviders(ctx, root)
	if err != nil {
		return err
	}
	if base != "" {
		if older, _, err := readLockedProviders(ctx, base); err == nil {
			for _, p := range older {
				if !slices.ContainsFunc(locked, func(q lockedProvider) bool { return p.address == q.address && p.version == q.version }) {
					locked = append(locked, p)
				}
			}
		}
	}
	view, done := (&Registry{types: map[string]*block{}}).WithCachedSchemas(ctx, root)
	defer done()
	for _, p := range locked {
		name := p.address + " " + p.version
		if types, partial := readReplacements(p.address, p.version); types != nil && !partial {
			fmt.Fprintln(log, "Provider source already read:", name)
			continue
		}
		types, partial, err := readProviderSource(ctx, view, p)
		if err == nil {
			err = writeReplacements(p, types, partial)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			fmt.Fprintf(log, "Provider source unavailable: %s: %v\n", name, err)
			continue
		}
		count := len(types)
		if types[configName].Config {
			count--
		}
		fmt.Fprintf(log, "Read provider source: %s, %d resource types\n", name, count)
		if partial {
			fmt.Fprintln(log, "Some lists of values are unavailable. Run the command again to add them.")
		}
	}
	return nil
}

func writeReplacements(p lockedProvider, types map[string]source.Facts, partial bool) error {
	path := replacementPath(p.address, p.version)
	data, err := json.Marshal(replacementFile{p.address, p.version, replacementFormat, types, partial})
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
	sourceRepository = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9-]+)/([A-Za-z0-9_-][A-Za-z0-9._-]*?)(?:\.git)?/?$`)
	sourceTag        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
)

func readProviderSource(ctx context.Context, view *Registry, p lockedProvider) (map[string]source.Facts, bool, error) {
	path, public := strings.CutPrefix(p.address, publicRegistry+"/")
	if !public {
		return nil, false, errors.New("only providers of the public registry are supported")
	}
	arguments := map[string][]string{}
	if archive := view.cached.archive(p.address); archive != nil {
		// The source of another version can have other arguments.
		same := view.cached.providers[p.address].version == p.version
		for typ := range archive.types {
			if typ == configName && !same || typ != configName && strings.ContainsAny(strings.TrimPrefix(typ, "data."), ".@") {
				continue
			}
			if b := view.declaredSchema(ResourceKey(p.address, typ)); b != nil && (typ != configName || b.ty.IsObjectType()) {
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
		return nil, false, errors.New("no cached schema")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	info, err := download(ctx, "https://"+publicRegistry+"/v1/providers/"+path+"/"+p.version)
	if err != nil {
		return nil, false, err
	}
	defer info.Close()
	var release struct{ Source, Tag string }
	if json.NewDecoder(io.LimitReader(info, maxReplacementsFile)).Decode(&release) != nil {
		return nil, false, errors.New("unexpected registry response")
	}
	repository := sourceRepository.FindStringSubmatch(release.Source)
	if repository == nil || !sourceTag.MatchString(release.Tag) {
		return nil, false, errors.New("its source is not a tagged GitHub release")
	}
	archive, err := download(ctx, "https://codeload.github.com/"+repository[1]+"/"+repository[2]+"/tar.gz/refs/tags/"+release.Tag)
	if err != nil {
		return nil, false, err
	}
	defer archive.Close()
	return source.Read(ctx, archive, arguments, new(source.Proxy).Package)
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
