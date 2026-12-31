// Command tfck diagnoses Terraform configurations without state.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/fix"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/provider"
)

type files []string

func (f *files) String() string     { return "variable files" }
func (f *files) Set(s string) error { *f = append(*f, s); return nil }
func main() {
	// One run lives for a moment, so memory is cheaper than collection.
	if os.Getenv("GOGC") == "" && !slices.Contains(os.Args[1:], "lsp") {
		debug.SetGCPercent(400)
		if os.Getenv("GOMEMLIMIT") == "" {
			debug.SetMemoryLimit(512 << 20) // Collect as usual above this size.
		}
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `Agents: start with tfck docs, or tfck docs search "QUERY" with an English query or a diagnostic code.

tfck checks Terraform configurations without state.

Usage
  tfck diagnose [DIR] [options]    Check a root module (alias: check); -p, -k or FILE:LINE:COL limits the report
  tfck fix [DIR] [options]         Preview fixes; use --write to apply them
  tfck debug [DIR] [options]       Print redacted intermediate results
  tfck type EXPR [options]         Inspect the type of an expression
  tfck explain EXPR [options]      Include dependencies and diagnostics
  tfck constraints TYPE.FIELD --catalog FILE
  tfck catalog MANIFEST...
  tfck init [DIR] [--provider-source [--base REV]]
                                   Install modules and providers without reading state, then cache schemas.
                                   The flag also downloads provider sources, including the versions locked at REV,
                                   to learn which changes replace a resource and which defaults change
  tfck schema [DIR]                Run verified providers to fill the schema cache
  tfck affected [DIR] --base REV   List root modules that changes since REV can affect
  tfck repository [DIR]            Check root modules against each other: shared state and remote state outputs
  tfck query -p PATTERN [DIR]      Find code with an ast-grep pattern, or declarations with -k 'variable#region';
                                   --info adds docs and references, -r rewrites
  tfck rename -p PATTERN -r NEW    Rename declarations in all modules; -U applies
  tfck delete -p PATTERN [DIR]     Remove blocks and arguments that nothing refers to; -U applies
  tfck move OLD NEW [DIR]          Move a file or directory and update paths; -U applies
  tfck lsp [options]               Start the language server on stdio
  tfck docs [ID]                   Browse the documentation of this version offline
  tfck docs search "QUERY"         Search it (JSON)
  tfck version                     Print the version

Options
  --root DIR                     Module for expression queries
  --offline                      Forbid provider execution
  --format text|json|sarif|github  Diagnostic output
  --mode symbolic|concrete       Use symbolic inputs or concrete values
  --var-file FILE                Add concrete inputs (repeatable)
  --profile compatible|strict    Enable additional checks in strict mode
  --schema FILE                  Provider schema snapshot
  --catalog FILE                 Reviewed constraint catalog
  --provider-validation rpc      Run trusted providers with process permissions
  --provider-bin [ADDRESS=]FILE  Use an explicit executable instead of discovery (repeatable)
  --base REV                     Also report renames without moved blocks and changes that break callers
  --require-complete             Exit 3 on deferred checks
  --fail-on error|warning        Select the blocking severity
  --suppress FILE                Apply reviewed diagnostic IDs
  --write                        Apply verified fixes (fix only)
  --unsafe                       Include opt-in rewrites (fix only)

Exit codes: 0 clean, 1 findings, 2 invocation failure, 3 incomplete.
For fix: 0 no edits or written, 1 previewed edits, 2 failure.`

func run(args []string, out, errOut io.Writer) (exit int) {
	fail := func(msg string) int { fmt.Fprintln(errOut, msg); return 2 }
	defer func() {
		if recover() != nil {
			exit = fail("Internal failure. Input details redacted.")
		}
	}()
	if len(args) > 1 && args[0] == "docs" && (args[1] == "--help" || args[1] == "-h") {
		fmt.Fprintln(out, docsUsage)
		return 0
	}
	if len(args) > 1 && (args[0] == "query" || args[0] == "rename" || args[0] == "delete" || args[0] == "move") && (slices.Contains(args, "--help") || slices.Contains(args, "-h")) {
		fmt.Fprintln(out, queryUsage)
		return 0
	}
	if len(args) == 0 || args[0] == "help" || slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		fmt.Fprintln(out, usage)
		return 0
	}
	command := args[0]
	providerSource, sourceBase := false, ""
	switch command {
	case "version", "--version":
		if _, err := fmt.Fprintln(out, "tfck", version); err != nil {
			return 2
		}
		return 0
	case "catalog":
		if provider.GenerateCatalog(out, args[1:]...) != nil {
			return fail("Invalid constraint manifest")
		}
		return 0
	case "docs":
		return docs(args[1:], out, errOut)
	case "query", "rename", "delete", "move":
		return query(args, out, errOut)
	case "affected":
		return affected(args[1:], out, errOut)
	case "repository":
		return repository(args[1:], out, errOut)
	case "schema", "init":
		if i := slices.Index(args, "--provider-source"); command == "init" && i > 0 {
			args, providerSource = slices.Delete(slices.Clone(args), i, i+1), true
		}
		if i := slices.Index(args, "--base"); providerSource && i > 0 && i+1 < len(args) {
			sourceBase = args[i+1]
			args = slices.Delete(args, i, i+2)
		}
		if len(args) > 2 || len(args) == 2 && (args[1] == "" || strings.HasPrefix(args[1], "-")) {
			return fail(usage)
		}
	case "diagnose", "check", "fix", "debug", "type", "explain", "constraints", "lsp":
	default:
		return fail(usage)
	}
	args = args[1:]
	target := ""
	positions := []string{}
	if command == "diagnose" || command == "check" {
		args = slices.DeleteFunc(slices.Clone(args), func(s string) bool {
			_, ok := lsp.ParsePosition(s)
			if ok {
				positions = append(positions, s)
			}
			return ok
		})
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		target = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("tfck", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", ".", "module root")
	format := fs.String("format", "text", "output format")
	mode := fs.String("mode", "symbolic", "analysis mode")
	profile := fs.String("profile", "compatible", "rule profile")
	schema := fs.String("schema", "", "schema snapshot")
	catalog := fs.String("catalog", "", "constraint catalog")
	validation := fs.String("provider-validation", "static", "static or rpc")
	offline := fs.Bool("offline", false, "forbid provider execution")
	suppress := fs.String("suppress", "", "reviewed diagnostic waivers")
	failOn := fs.String("fail-on", "error", "failure threshold")
	base := fs.String("base", "", "base revision to compare with")
	complete := fs.Bool("require-complete", false, "fail on incomplete checks")
	var write, unsafe bool
	if command == "fix" {
		fs.BoolVar(&write, "write", false, "write verified fixes")
		fs.BoolVar(&unsafe, "unsafe", false, "include opt-in rewrites")
	}
	only := map[string]string{}
	if command == "diagnose" || command == "check" {
		for name, key := range map[string]string{"p": "-p", "pattern": "-p", "k": "-k", "kind": "-k", "strictness": "--strictness"} {
			fs.Func(name, "limit the report", func(s string) error { only[key] = s; return nil })
		}
	}
	var vars, binaries files
	fs.Var(&vars, "var-file", "concrete input file")
	fs.Var(&binaries, "provider-bin", "trusted executable, optionally prefixed with ADDRESS=")
	if fs.Parse(args) != nil || fs.NArg() > 1 || fs.NArg() > 0 && target != "" {
		return fail(usage)
	}
	if fs.NArg() == 1 {
		target = fs.Arg(0)
	}
	if command == "lsp" && target != "" {
		return fail("LSP uses document URIs to select modules")
	}
	if *base != "" && command != "diagnose" && command != "check" {
		return fail("--base applies to diagnose")
	}
	var selected lsp.Query
	limited := len(only)+len(positions) > 0
	if limited {
		var err error
		if selected, positions, err = selection(only, positions); err != nil || len(positions) > 0 {
			return fail("Give one of -p, -k and FILE:LINE:COLUMN\nSee tfck query --help")
		}
	}
	if *failOn != "warning" && *failOn != "error" {
		return fail(usage)
	}
	if *profile != "compatible" && *profile != "strict" || *mode != "symbolic" && *mode != "concrete" || *format != "text" && *format != "json" && (*format != "sarif" && *format != "github" || command == "fix") {
		return fail(usage)
	}
	rpc := *validation == "rpc"
	if !rpc && (*validation != "static" || len(binaries) != 0) || rpc && *offline {
		return fail("RPC requires explicit --provider-validation rpc without --offline")
	}
	if target != "" && (command == "diagnose" || command == "check" || command == "fix" || command == "debug" || command == "schema" || command == "init") {
		*root = target
	}
	signals := []os.Signal{os.Interrupt}
	if command == "lsp" {
		signals = append(signals, syscall.SIGTERM)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), signals...)
	defer cancel()
	if command == "init" {
		if err := installDependencies(ctx, *root, errOut); err != nil {
			return fail(err.Error())
		}
		command = "schema"
	}
	reg, err := provider.Load(*schema, *catalog)
	if err != nil {
		return fail("Cannot load schema or catalog")
	}
	defer reg.Close()
	if command == "schema" || rpc && command != "lsp" {
		if len(binaries) == 0 {
			cached, warnings, err := reg.AttachDiscovered(ctx, *root)
			if err != nil {
				return fail(provider.DiscoveryMessage(err))
			}
			for _, warning := range warnings {
				fmt.Fprintln(errOut, warning)
			}
			if command == "schema" {
				for _, entry := range cached {
					if _, err := fmt.Fprintln(out, "Cached", entry); err != nil {
						return fail("Cannot print cached providers")
					}
				}
				if providerSource {
					dir := ""
					if sourceBase != "" {
						base, cleanup, err := baseRoot(ctx, *root, sourceBase)
						defer cleanup()
						if err != nil {
							return fail(err.Error())
						}
						dir = base
					}
					if err := provider.ReadProviderSources(ctx, *root, dir, errOut); err != nil {
						return fail(provider.DiscoveryMessage(err))
					}
				}
				if len(warnings) > 0 {
					return 2
				}
				return 0
			}
		} else if err := reg.Attach(ctx, binaries...); err != nil {
			return fail("Provider unavailable")
		}
	} else if !rpc && command != "lsp" && command != "constraints" {
		view, closeCache := reg.WithCachedSchemas(ctx, *root)
		defer closeCache()
		reg = view
	}
	opt := analysis.Options{Trace: command == "debug" || command == "explain" || command == "type", Root: *root, Provider: reg, Vars: vars, Strict: *profile == "strict", Concrete: *mode == "concrete" || len(vars) > 0}
	if command != "lsp" && command != "constraints" {
		if opt.Rules, err = analysis.ReadRules(*root); err != nil {
			return fail(err.Error())
		}
	}
	enc := json.NewEncoder(out)
	switch command {
	case "fix":
		suppressed, err := readWaivers(*suppress)
		if err != nil {
			return fail("Invalid suppression file")
		}
		result, err := fix.Plan(ctx, opt, unsafe, suppressed, errOut)
		if err != nil {
			return fail("Fix analysis unavailable. Check input files.")
		}
		if write {
			if err := result.Write(ctx, opt.Root); err != nil {
				return fail(err.Error())
			}
		}
		if *format == "json" {
			err = enc.Encode(result.Edits)
		} else if !write {
			err = result.Diff(out)
		}
		if err != nil {
			return fail("Cannot print fixes")
		}
		if !write && len(result.Edits) > 0 {
			return 1
		}
		return 0
	case "lsp":
		opt.Cache = new(analysis.SyntaxCache)
		var start lsp.ProviderSession
		if rpc {
			start = editorRPC(opt, *schema, *catalog, binaries)
		} else {
			start = editorCases(opt)
		}
		err := lsp.ServeWithProviders(ctx, os.Stdin, out, func(ctx context.Context, root string, files map[string][]byte) []lsp.Diagnostic {
			return editorDiagnostics(ctx, opt, root, files)
		}, start, editorArguments(ctx, opt))
		if err != nil {
			return fail("LSP transport failed")
		}
		return 0
	case "constraints":
		idx := strings.LastIndexByte(target, '.')
		if idx <= 0 || idx == len(target)-1 {
			return fail("Expected resource.attribute")
		}
		k, a := target[:idx], target[idx+1:]
		rules, ok := analysis.LockedConstraints(opt, k, a)
		if !ok {
			return fail("Provider catalog unavailable for this lockfile")
		}
		if enc.Encode(rules) != nil {
			return 2
		}
		return 0
	case "type", "explain":
		if target == "" {
			return fail(usage)
		}
		opt.Query = target
	case "diagnose", "check":
		opt.Cases = true
		if *base != "" {
			dir, cleanup, err := baseRoot(ctx, *root, *base)
			defer cleanup()
			if err != nil {
				return fail(err.Error())
			}
			opt.Base = dir
			opt.Source, opt.BaseSource = provider.LockedSourceFacts(ctx, *root), provider.LockedSourceFacts(ctx, dir)
		}
	case "debug":
	default:
		return fail(usage)
	}
	r, err := analysis.Analyze(ctx, opt)
	if err == provider.ErrDuplicateProvider {
		return fail("Provider unavailable")
	}
	if err != nil {
		return fail("Analysis unavailable. Check input files.")
	}
	if *suppress != "" && waive(&r, *suppress) != nil {
		return fail("Invalid suppression file")
	}
	if limited {
		if err := limit(ctx, &r, *root, selected); err != nil {
			return fail(err.Error())
		}
	}
	switch {
	case command == "debug" || command == "explain":
		err = enc.Encode(map[string]any{"schema_version": r.Version, "nodes": r.Nodes, "query": r.Answer, "report": r})
	case command == "type":
		err = enc.Encode(r.Answer)
	default:
		err = printReport(out, *format, *root, r)
	}
	failOnWarning := *failOn == "warning"
	warnings := failOnWarning && slices.ContainsFunc(r.Diagnostics, func(d analysis.Diagnostic) bool { return d.Severity == "warning" })
	return reportExit(err != nil, r.Errors > 0, warnings, failOnWarning, r.Deferred > 0, *complete)
}

// limit keeps what concerns the selected code.
func limit(ctx context.Context, r *analysis.Report, root string, selected lsp.Query) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	dirs := []string{root}
	for dir := range r.LocalDirs {
		if dir = filepath.Join(root, dir); !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs[1:])
	area, err := lsp.Locate(ctx, dirs, selected)
	if err != nil {
		return err
	}
	outside := func(d analysis.Diagnostic) bool {
		at := d.Range
		return !area.Overlaps(filepath.Join(root, filepath.FromSlash(at.File)), at.Line, at.Column, at.EndLine, at.EndColumn)
	}
	r.Diagnostics = slices.DeleteFunc(r.Diagnostics, outside)
	r.InSource = slices.DeleteFunc(r.InSource, outside)
	r.Errors, r.Deferred = 0, 0
	for _, d := range r.Diagnostics {
		switch d.Severity {
		case "error":
			r.Errors++
		case "deferred":
			r.Deferred++
		}
	}
	return nil
}

func printReport(out io.Writer, format, root string, r analysis.Report) error {
	enc := json.NewEncoder(out)
	switch format {
	case "json":
		return enc.Encode(r)
	case "sarif":
		return enc.Encode(sarif(r))
	case "github":
		if err := githubAnnotations(out, root, r); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "%s: %d errors, %d deferred, %d suppressed\n", filepath.ToSlash(root), r.Errors, r.Deferred, len(r.Suppressed))
		return err
	}
	for _, d := range r.Diagnostics {
		if _, err := fmt.Fprintf(out, "%s:%d:%d %s [%s] %s\n", d.Range.File, d.Range.Line, d.Range.Column, d.Severity, d.Code, d.Message); err != nil {
			return err
		}
		for _, extra := range detailLines(d) {
			if _, err := fmt.Fprintln(out, " ", extra); err != nil {
				return err
			}
		}
	}
	_, err := fmt.Fprintf(out, "%d errors, %d deferred, %d suppressed\n", r.Errors, r.Deferred, len(r.Suppressed))
	return err
}

type obj = map[string]any

func sarif(r analysis.Report) obj {
	results := []obj{}
	add := func(d analysis.Diagnostic, inSource bool) {
		level := d.Severity
		if level == "deferred" {
			level = "note"
		}
		loc := d.Range
		location := obj{"artifactLocation": obj{"uri": (&url.URL{Path: loc.File}).EscapedPath()}, "region": obj{"startLine": loc.Line, "startColumn": loc.Column}}
		result := obj{"ruleId": d.Code, "level": level, "message": obj{"text": d.Message}, "locations": []obj{{"physicalLocation": location}}, "partialFingerprints": obj{"tfck/v1": d.ID}}
		if d.Details != (provider.Details{}) {
			result["properties"] = d.Details
		}
		if inSource {
			result["suppressions"] = []obj{{"kind": "inSource"}}
		}
		results = append(results, result)
	}
	for _, d := range r.Diagnostics {
		add(d, false)
	}
	for _, d := range r.InSource {
		add(d, true)
	}
	return obj{"version": "2.1.0", "runs": []obj{{"tool": obj{"driver": obj{"name": "tfck", "version": version}}, "columnKind": "unicodeCodePoints", "results": results}}}
}
