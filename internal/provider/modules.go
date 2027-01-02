package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hashicorp/go-version"
	tfaddr "github.com/hashicorp/terraform-registry-address"
)

// ModuleCall is a call of a module that is not a local directory.
type ModuleCall struct {
	Key        string // The names of the calls that lead to it.
	Source     string
	Recorded   string // Source as Terraform writes it in a manifest.
	Constraint string
}

// ErrForeignSource marks what only the terraform command can install.
var ErrForeignSource = errors.New("this kind of source needs the terraform command")

// ModuleInstaller fetches packages once, however many calls use them.
type ModuleInstaller struct {
	dir      string            // Holds the packages until Close.
	packages map[string]string // Directories by repository and revision.
	releases map[string][]string
}

func NewModuleInstaller() (*ModuleInstaller, error) {
	dir, err := os.MkdirTemp("", "tfck-modules-")
	if err != nil {
		return nil, errors.New("cannot create a temporary directory")
	}
	return &ModuleInstaller{dir: dir, packages: map[string]string{}, releases: map[string][]string{}}, nil
}

func (i *ModuleInstaller) Close() { os.RemoveAll(i.dir) }

// Install copies the package of a call to a directory. It returns the directory
// of the module in the package, and its version in a registry.
func (i *ModuleInstaller) Install(ctx context.Context, call ModuleCall, to string) (subdir, release string, err error) {
	source := call.Source
	if addr, err := tfaddr.ParseModuleSource(source); err == nil {
		api, err := i.registry(ctx, addr.Package)
		if err != nil {
			return "", "", err
		}
		if release, err = i.release(ctx, api, call.Constraint); err != nil {
			return "", "", err
		}
		if source, err = moduleLocation(ctx, api+"/"+release+"/download"); err != nil {
			return "", "", err
		}
		subdir = addr.Subdir
	}
	repository, inside, ref, ok := gitSource(source)
	if !ok {
		return "", "", ErrForeignSource
	}
	dir, err := i.checkout(ctx, repository, ref)
	if err != nil {
		return "", "", err
	}
	if err := os.RemoveAll(to); err != nil {
		return "", "", errors.New("cannot replace the installed module")
	}
	if err := os.CopyFS(to, os.DirFS(dir)); err != nil {
		return "", "", errors.New("cannot write the module")
	}
	return path.Join(inside, subdir), release, nil
}

func (i *ModuleInstaller) registry(ctx context.Context, p tfaddr.ModulePackage) (string, error) {
	return endpoint(ctx, string(p.Host), "modules.v1", p.ForRegistryProtocol())
}

func (i *ModuleInstaller) release(ctx context.Context, api, constraint string) (string, error) {
	known, ok := i.releases[api]
	if !ok {
		var list struct {
			Modules []struct{ Versions []struct{ Version string } }
		}
		if err := getJSON(ctx, api+"/versions", &list); err != nil {
			return "", err
		}
		for _, m := range list.Modules {
			for _, v := range m.Versions {
				known = append(known, v.Version)
			}
		}
		i.releases[api] = known
	}
	return newest(known, constraint)
}

// newest selects like Terraform: a prerelease only if the constraint names it.
func newest(versions []string, constraint string) (string, error) {
	permitted, err := version.NewConstraint(cmpOr(constraint, ">= 0"))
	if err != nil {
		return "", errors.New("invalid version constraint")
	}
	var best *version.Version
	for _, text := range versions {
		v, err := version.NewVersion(text)
		if err != nil || !safeVersion.MatchString(text) || !permitted.Check(v) || v.Prerelease() != "" && !strings.Contains(constraint, v.String()) {
			continue
		}
		if best == nil || v.GreaterThan(best) {
			best = v
		}
	}
	if best == nil {
		return "", errors.New("no version matches " + cmpOr(constraint, "this platform"))
	}
	return best.Original(), nil
}

var safeVersion = regexp.MustCompile(`^v?[0-9]+(?:\.[0-9]+){0,2}(?:[-+][0-9A-Za-z.+-]+)?$`)

// moduleLocation asks a registry where the package of a version is.
func moduleLocation(ctx context.Context, address string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", errors.New("invalid address")
	}
	req.Header.Set("User-Agent", "tfck")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", errors.New("download failed")
	}
	defer res.Body.Close()
	location := res.Header.Get("X-Terraform-Get")
	if res.StatusCode == http.StatusOK && location == "" {
		var body struct{ Location string }
		_ = json.NewDecoder(res.Body).Decode(&body)
		location = body.Location
	}
	if res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusOK || location == "" {
		return "", fmt.Errorf("the module registry answered with status %d", res.StatusCode)
	}
	return location, nil
}

var (
	gitHost  = regexp.MustCompile(`^(github\.com|bitbucket\.org)/([^/?]+/[^/?]+?)(?:\.git)?(//[^?]*)?(\?.*)?$`)
	scpStyle = regexp.MustCompile(`^(?:ssh://)?([A-Za-z0-9._-]+@[A-Za-z0-9.-]+):([^0-9/][^?]*|[0-9]+[^0-9/?][^?]*)(\?.*)?$`)
	gitRef   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+@-]*$`)
)

// gitSource reads a source address that leads to a Git repository.
func gitSource(source string) (repository, subdir, ref string, ok bool) {
	text, forced := strings.CutPrefix(source, "git::")
	if m := gitHost.FindStringSubmatch(text); m != nil {
		text, forced = "https://"+m[1]+"/"+m[2]+".git"+m[3]+m[4], true
	} else if m := scpStyle.FindStringSubmatch(text); m != nil {
		text, forced = "ssh://"+m[1]+"/"+m[2]+m[3], true
	}
	u, err := url.Parse(text)
	if !forced || err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "ssh" && u.Scheme != "http" {
		return "", "", "", false
	}
	query := u.Query()
	ref = query.Get("ref")
	query.Del("ref")
	query.Del("depth")
	if len(query) > 0 || ref != "" && !gitRef.MatchString(ref) || strings.HasPrefix(u.Host, "-") {
		return "", "", "", false
	}
	u.RawQuery = ""
	u.Path, subdir, _ = strings.Cut(u.Path, "//")
	if subdir != "" && !filepath.IsLocal(filepath.FromSlash(subdir)) || strings.ContainsAny(subdir, "*?[") {
		return "", "", "", false
	}
	return u.String(), subdir, ref, true
}

// checkout fetches one revision of a repository with the git command, which
// knows the credentials of the user.
func (i *ModuleInstaller) checkout(ctx context.Context, repository, ref string) (string, error) {
	key := repository + "?" + ref
	if dir, ok := i.packages[key]; ok {
		return dir, nil
	}
	if _, err := exec.LookPath("git"); err != nil {
		return "", errors.New("git is needed to install modules")
	}
	dir, err := os.MkdirTemp(i.dir, "")
	if err != nil {
		return "", errors.New("cannot create a temporary directory")
	}
	git := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		var output bytes.Buffer
		cmd.Stderr = &output
		if err := cmd.Run(); err != nil {
			lines := strings.Split(strings.TrimSpace(output.String()), "\n")
			return errors.New("git: " + lines[len(lines)-1])
		}
		return nil
	}
	if err := git("init", "--quiet"); err != nil {
		return "", err
	}
	if err := git("fetch", "--quiet", "--depth=1", "--no-tags", "--", repository, cmpOr(ref, "HEAD")); err == nil {
		err = git("checkout", "--quiet", "--detach", "FETCH_HEAD")
		if err != nil {
			return "", err
		}
	} else {
		// A server can refuse to send a commit by its hash, and a short hash
		// needs the whole history.
		if ref == "" || ctx.Err() != nil {
			return "", err
		}
		if all := git("fetch", "--quiet", "--tags", "--", repository, "+refs/heads/*:refs/remotes/origin/*"); all != nil {
			return "", all
		}
		if err := git("checkout", "--quiet", "--detach", ref); err != nil {
			return "", err
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".gitmodules")); err == nil {
		if err := git("submodule", "--quiet", "update", "--init", "--recursive", "--depth=1"); err != nil {
			return "", err
		}
	}
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		return "", errors.New("cannot write the module")
	}
	i.packages[key] = dir
	return dir, nil
}
