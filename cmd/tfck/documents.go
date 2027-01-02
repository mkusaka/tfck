package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/bmatcuk/doublestar/v4"
	goversion "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/document"
	"github.com/mkusaka/tfck/internal/provider"
)

func isDocument(name string) bool {
	return strings.HasSuffix(name, ".md") || strings.HasSuffix(name, ".markdown")
}

// checkDocuments checks the examples in Markdown files. Unless the options name
// the providers, they are those of the current directory, as if each example were
// part of it. Without a page, those of the first published provider are checked.
func (r *request) checkDocuments() int {
	fail := func(err error) int { fmt.Fprintln(r.errOut, err); return 2 }
	if r.limited || r.complete || r.action != "" || r.base != "" || len(r.vars) > 0 || r.rpc() {
		return fail(errors.New("the examples in Markdown files can be checked, but not searched, changed, compared or given inputs"))
	}
	pages := map[string]bool{}
	for _, text := range r.places {
		if !isDocument(text) {
			return fail(errors.New("check Markdown files and configurations one after the other"))
		}
		found := []string{text}
		if _, err := os.Stat(text); err != nil {
			if found, err = doublestar.FilepathGlob(text, doublestar.WithFilesOnly(), doublestar.WithNoFollow()); err != nil || len(found) == 0 {
				return fail(fmt.Errorf("no such file or directory: %s", text))
			}
		}
		for _, name := range found {
			pages[filepath.ToSlash(filepath.Clean(name))] = true
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	names := sortedKeys(pages)
	empty, err := os.MkdirTemp("", "tfck-document-")
	if err != nil {
		return fail(errors.New("cannot create a temporary directory"))
	}
	defer os.RemoveAll(empty)
	root, base := ".", "" // base has the pages of a release.
	if len(r.releases)+len(r.binaries) > 0 {
		root = filepath.Join(empty, "providers") // What a lockfile selects here is another version.
		if err := os.Mkdir(root, 0o700); err != nil {
			return fail(errors.New("cannot create a temporary directory"))
		}
		releases, err := r.selectReleases(ctx)
		if err != nil {
			return fail(err)
		}
		if err := r.lockReleases(ctx, releases, root); err != nil {
			return fail(err)
		}
		if len(names) == 0 {
			if r.offline {
				return fail(errors.New("name the pages. --offline forbids to download the published documentation"))
			}
			base = filepath.Join(empty, "documentation")
			if names, err = releases[0].Documentation(ctx, base); err != nil {
				return fail(fmt.Errorf("%s: %w", releases[0].Address, err))
			}
			slices.Sort(names)
		}
	}
	opt, release, err := r.options(ctx, root, r.errOut)
	if err != nil {
		return fail(err)
	}
	defer release()
	if opt.Rules, err = analysis.ReadRules("."); err != nil {
		return fail(err)
	}
	if len(r.binaries) > 0 {
		binaries, err := addressed(r.binaries, names)
		if err != nil {
			return fail(err)
		}
		if r.offline {
			return fail(errors.New("--provider-bin starts the provider to read its schema, which --offline forbids"))
		}
		if opt.Provider.AttachSchemas(ctx, binaries...) != nil {
			return fail(errors.New("cannot read the schema of the provider executable"))
		}
	}
	// The constraints of one example do not matter for the others.
	opt.Provider.AssumeVersions(func(string, string) bool { return true })
	pagesRoot := filepath.Join(empty, "page")
	if err := os.Mkdir(pagesRoot, 0o700); err != nil {
		return fail(errors.New("cannot create a temporary directory"))
	}
	opt.Root, opt.Disk = pagesRoot, analysis.ExcerptDisk()

	found, errs := make([][]analysis.Diagnostic, len(names)), make([]error, len(names))
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, min(8, runtime.GOMAXPROCS(0))))
	for i, name := range names {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					errs[i] = errors.New("Internal failure. Input details redacted.")
				}
				<-slots
			}()
			found[i], errs[i] = checkPage(ctx, base, name, opt)
		})
	}
	wg.Wait()
	report := analysis.Report{Version: "1.0", Diagnostics: []analysis.Diagnostic{}}
	warnings := false
	for i, name := range names {
		if errs[i] != nil {
			return fail(fmt.Errorf("%s: %w", name, errs[i]))
		}
		for _, d := range found[i] {
			if _, ok := r.reasons[d.ID]; ok && d.Suppressible() {
				report.Suppressed = append(report.Suppressed, d.ID)
				continue
			}
			switch d.Severity {
			case "error":
				report.Errors++
			case "deferred":
				report.Deferred++
			case "warning":
				warnings = true
			}
			if showFinding(d.Severity, r.level) {
				report.Diagnostics = append(report.Diagnostics, d)
			}
		}
	}
	err = printReport(r.out, r.format, jsonReport{Report: report, full: r.level == "info", excerpt: true})
	return reportExit(err != nil, report.Errors > 0, warnings, r.failOn == "warn", report.Deferred > 0, r.requireComplete)
}

// selectReleases finds the versions of published providers such as
// acme/acme@1.2.3.
func (r *request) selectReleases(ctx context.Context) ([]provider.Release, error) {
	var out []provider.Release
	for _, text := range r.releases {
		source, constraint, _ := strings.Cut(text, "@")
		constraint = strings.TrimPrefix(constraint, "v")
		address := provider.SourceAddress(source)
		if _, err := goversion.NewConstraint(constraint); address == "" || constraint != "" && err != nil {
			return nil, fmt.Errorf("--provider needs a source address and a version, such as hashicorp/aws@6.0.0, not %s", text)
		}
		if _, err := goversion.NewVersion(constraint); err != nil && r.offline {
			return nil, errors.New("--offline needs an exact version")
		}
		release, err := provider.FindRelease(ctx, address, constraint)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", text, err)
		}
		out = append(out, release)
	}
	return out, nil
}

// lockReleases writes a lockfile for releases, whose schemas are cached then.
func (r *request) lockReleases(ctx context.Context, releases []provider.Release, root string) error {
	var lock strings.Builder
	for _, p := range releases {
		hash, cached := provider.CachedRelease(p.Address, p.Version)
		if !cached {
			if r.offline {
				return errors.New("the schema of this provider version is not cached. Run once without --offline to read it")
			}
			fmt.Fprintf(r.errOut, "Reading the schema of %s %s\n", p.Address, p.Version)
			var err error
			if hash, err = p.CacheSchemas(ctx); err != nil {
				return fmt.Errorf("%s %s: %w", p.Address, p.Version, err)
			}
		}
		fmt.Fprintf(&lock, "provider %q {\n  version = %q\n  hashes = [%q]\n}\n", p.Address, p.Version, hash)
	}
	return os.WriteFile(filepath.Join(root, ".terraform.lock.hcl"), []byte(lock.String()), 0o600)
}

// addressed completes executables such as terraform-provider-acme with the
// source that the pages give for acme.
func addressed(binaries, pages []string) ([]string, error) {
	var out []string
	for _, text := range binaries {
		if source, _, ok := strings.Cut(text, "="); ok && provider.SourceAddress(source) != "" {
			out = append(out, text)
			continue
		}
		name, ok := strings.CutPrefix(strings.TrimSuffix(filepath.Base(text), ".exe"), "terraform-provider-")
		name, _, _ = strings.Cut(name, "_")
		if !ok || provider.ImpliedSource(name) == "" {
			return nil, fmt.Errorf("--provider-bin needs the source address as well, such as acme/acme=%s", text)
		}
		source := "hashicorp/" + name
		named := regexp.MustCompile(`(?i)\bsource\s*=\s*"([^"]+/` + regexp.QuoteMeta(name) + `)"`)
		for _, page := range pages {
			text, _ := os.ReadFile(page) // checkPage reports it.
			if m := named.FindSubmatch(text); m != nil && provider.SourceAddress(string(m[1])) != "" {
				source = string(m[1])
				break
			}
		}
		out = append(out, source+"="+text)
	}
	return out, nil
}

// checkPage analyzes each example of a page by itself.
func checkPage(ctx context.Context, base, name string, opt analysis.Options) ([]analysis.Diagnostic, error) {
	page, err := os.ReadFile(filepath.Join(base, name))
	if err != nil {
		return nil, errors.New("cannot read the file")
	}
	var out []analysis.Diagnostic
	examples, declared := document.Examples(name, page, opt.Provider.SourceOf)
	for i, e := range examples {
		const file = "example.tf"
		opt.Files = map[string][]byte{file: e.Source, document.AssumedName: e.Assumed}
		opt.Assumed = map[string]bool{}
		for key := range e.Addresses {
			opt.Assumed[key] = true
		}
		report, err := analysis.Analyze(ctx, opt)
		if err != nil {
			return nil, errors.New("the examples cannot be analyzed")
		}
		add := func(d analysis.Diagnostic) {
			d.Range.File, d.Related = name, nil
			d.ID = fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%s", name, i, d.ID)))[:24]
			out = append(out, d)
		}
		warn := func(code, message string, at hcl.Range) {
			add(analysis.Diagnostic{Code: code, Severity: "warning", Certainty: "possible", Message: message, ID: message, Range: analysis.Location{Line: at.Start.Line, Column: at.Start.Column, EndLine: at.End.Line, EndColumn: at.End.Column}})
		}
		undeclared := map[string]bool{}
		for _, d := range report.Diagnostics {
			key, missing := strings.CutPrefix(d.Message, "Undeclared reference ")
			at, assumed := e.Addresses[d.Address]
			switch {
			case d.Range.File == document.AssumedName && assumed && d.Code == "TFCK-V013":
				d.Range = analysis.Location{Line: at.Start.Line, Column: at.Start.Column, EndLine: at.End.Line, EndColumn: at.End.Column}
				add(d)
			case d.Range.File != file || !concernsExample(d):
			case d.Code == "TFCK_PROVIDER" && strings.HasPrefix(d.Message, "No provider configuration "):
				d.Severity, d.Certainty = "warning", "possible"
				add(d)
			case d.Code == "TFCK_REFERENCE" && missing:
				key, _, _ = strings.Cut(key, ". ") // The advice about try.
				if !declared[key] && !undeclared[key] {
					undeclared[key] = true
					d.Severity, d.Certainty, d.Message, d.Suggestion = "warning", "possible", key+" is not declared on this page", ""
					add(d)
				}
			default:
				if d.Severity == "error" && placeholder(d) {
					d.Severity, d.Certainty = "warning", "possible"
				}
				add(d)
			}
		}
		for key, at := range e.Addresses {
			if !declared[key] {
				warn("TFCK_REFERENCE", key+" is not declared on this page", at)
			}
		}
		for _, f := range e.Files {
			warn("TFCK_EXPRESSION", "The file that "+f.Name+" reads is not checked", f.At)
		}
	}
	slices.SortStableFunc(out, func(a, b analysis.Diagnostic) int {
		return cmp.Or(cmp.Compare(a.Range.Line, b.Range.Line), cmp.Compare(a.Range.Column, b.Range.Column), cmp.Compare(a.Message, b.Message))
	})
	return out, nil
}

// concernsExample leaves out what an excerpt may omit, and advice.
func concernsExample(d analysis.Diagnostic) bool {
	switch {
	case d.Code == "TFCK-V002", d.Code == "TFCK_REQUIRED", d.Code == "TFCK_MODULE":
		return false
	case d.Code == "TFCK-V007" && (strings.Contains(d.Message, " at_least_one_of") || strings.Contains(d.Message, " required_with") || strings.Contains(d.Message, " block_count") || strings.Contains(d.Message, " exactly_one_of") && (d.Actual == "" || d.Actual == "null")):
		return false
	case d.Severity == "deferred":
		return d.Code == "TFCK_SCHEMA"
	case d.Severity == "warning":
		return strings.HasPrefix(d.Code, "TFCK-V")
	}
	return d.Severity == "error"
}

// placeholder reports whether a made-up value explains a finding.
func placeholder(d analysis.Diagnostic) bool {
	if (d.Code == "TFCK-V007" || d.Code == "TFCK-V006") && (strings.Contains(d.Actual, "example") || strings.ContainsAny(d.Actual, "<{")) && strings.HasPrefix(d.Actual, "\"") {
		return true
	}
	for _, kind := range []string{" regex", " not_regex", " format", " length_range"} {
		if d.Code == "TFCK-V007" && strings.Contains(d.Message, kind) {
			return true
		}
	}
	return false
}
