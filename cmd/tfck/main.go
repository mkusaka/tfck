// Command tfck checks, finds and changes Terraform configurations without state.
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
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"github.com/mkusaka/tfck"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/fix"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/provider"
)

type files []string

var commands = []string{"init", "schema", "affected", "debug", "type", "explain", "constraints", "catalog", "lsp", "docs", "skill", "version"}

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

const usage = `Agents: tfck skill explains how to work with tfck. tfck docs CODE explains a finding,
and tfck docs search "QUERY" finds the rest. Use --format json for fixes and exact ranges.

tfck checks, finds and changes Terraform configurations without state.

Usage
  tfck [PLACE...] [-p PATTERN | -k SELECTOR] [options]
  tfck [PLACE...] [-p PATTERN | -k SELECTOR] ACTION [--dry-run]

Places (default: the current directory)
  modules/app  main.tf  'modules/**'  A directory with all below it, a file, or a pattern
  modules/app/main.tf:12:9           The declaration of the name there, or the block around it
  The root modules that call a place are analyzed as well.

Code in these places
  -p 'instance_type = $TYPE'         An ast-grep pattern: $X is one node, $$$ any number
  -p 'resource "aws_instance" $N { $$$ count = $C $$$ }'
  -k 'variable#size'                 An esquery-like selector: a kind and a name
  -k 'aws_instance[instance_type="t3.micro"]'  -k ':unused'  -k 'aws_security_group > ingress'
  --strictness relaxed               With -p, match nothing that the pattern leaves out

Suggestions
  --complete TEXT                    What can follow unfinished code, in a directory or at a position:
                                     --complete 'resource "aws_sqs_queue" "q" { ', --complete 'count = var.'

Output
  --level info|warn|error            info adds docs, types and references of the symbols, and unused code.
                                     Default: warn, or info with -p, -k or a position
  --format text|json|sarif|github    JSON lists the matches in the format of ast-grep

Actions change files at once. --dry-run prints the changes instead
  --fix [--unsafe]                   Apply verified repairs, or also opt-in rewrites
  --rewrite, -r TEMPLATE             Replace each match of -p: -p 'lookup($M, $K)' -r '$M[$K]'
  --rename NAME                      Rename declarations with all references and callers, and add moved blocks:
                                     -p 'variable $N { $$$ }' --rename 'app_$N'
  --delete                           Remove blocks and arguments, unless something still refers to them
  --move PATH                        Move a file or module directory and update the paths that lead there

Analysis
  --base REV                         Also report renames without moved blocks and changes that break callers
  --mode symbolic|concrete           Use symbolic inputs or concrete values
  --var-file FILE                    Add concrete inputs for one root module (repeatable)
  --profile compatible|strict        Enable additional checks in strict mode
  --schema FILE                      Provider schema snapshot
  --catalog FILE                     Reviewed constraint catalog
  --provider-validation rpc          Run trusted providers with process permissions
  --provider-bin [ADDRESS=]FILE      Use an explicit executable instead of discovery (repeatable)
  --offline                          Forbid provider execution
  --suppress FILE                    Apply reviewed diagnostic IDs
  --fail-on error|warn               Select the blocking severity
  --require-complete                 Exit 3 on deferred checks

Other commands
  tfck init [DIR] [--provider-source [--base REV]]
                                     Install modules and providers without reading state, then cache schemas.
                                     The flag also downloads provider sources, including the versions locked at
                                     REV, to learn permitted values, and which changes replace a resource or change a default
  tfck schema [DIR]                  Run verified providers to fill the schema cache
  tfck affected [DIR] --base REV     List root modules that changes since REV can affect
  tfck debug [DIR]                   Print redacted intermediate results
  tfck type EXPR, tfck explain EXPR  Inspect an expression in the module of --root DIR
  tfck constraints TYPE.FIELD --catalog FILE, tfck catalog MANIFEST...
  tfck lsp                           Start the language server on stdio
  tfck docs [ID | CODE], tfck docs search "QUERY"
                                     Browse the documentation of this version offline
  tfck skill                         Print the skill for coding agents
  tfck version
  A directory with such a name needs ./ in front.

Exit codes: 0 clean or changed, 1 findings, or changes that --dry-run held back, 2 failure or nothing matched, 3 incomplete.`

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
	if len(args) > 0 && args[0] == "help" || slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		fmt.Fprintln(out, usage)
		return 0
	}
	if len(args) == 0 {
		return check(args, out, errOut)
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
	case "skill":
		if _, err := io.WriteString(out, tfck.Skill); err != nil {
			return 2
		}
		return 0
	case "docs":
		return docs(args[1:], out, errOut)
	case "affected":
		return affected(args[1:], out, errOut)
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
	case "debug", "type", "explain", "constraints", "lsp":
	default:
		return check(args, out, errOut)
	}
	args = args[1:]
	target := ""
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
	failOn := fs.String("fail-on", "error", "failure threshold")
	complete := fs.Bool("require-complete", false, "fail on incomplete checks")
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
	if *failOn != "warn" && *failOn != "error" {
		return fail(usage)
	}
	if *profile != "compatible" && *profile != "strict" || *mode != "symbolic" && *mode != "concrete" || *format != "text" && *format != "json" {
		return fail(usage)
	}
	rpc := *validation == "rpc"
	if !rpc && (*validation != "static" || len(binaries) != 0) || rpc && *offline {
		return fail("RPC requires explicit --provider-validation rpc without --offline")
	}
	if target != "" && (command == "debug" || command == "schema" || command == "init") {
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
	switch {
	case command == "debug" || command == "explain":
		err = enc.Encode(map[string]any{"schema_version": r.Version, "nodes": r.Nodes, "query": r.Answer, "report": r})
	case command == "type":
		err = enc.Encode(r.Answer)
	}
	failOnWarning := *failOn == "warn"
	warnings := failOnWarning && slices.ContainsFunc(r.Diagnostics, func(d analysis.Diagnostic) bool { return d.Severity == "warning" })
	return reportExit(err != nil, r.Errors > 0, warnings, failOnWarning, r.Deferred > 0, *complete)
}

func printReport(out io.Writer, format string, r jsonReport) error {
	enc := json.NewEncoder(out)
	switch format {
	case "json":
		return enc.Encode(r)
	case "sarif":
		return enc.Encode(sarif(r.Report))
	case "github":
		if err := githubAnnotations(out, r.Report); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "%d errors, %d deferred, %d suppressed\n", r.Errors, r.Deferred, len(r.Suppressed))
		return err
	}
	var head strings.Builder
	for _, e := range r.Fixed {
		fmt.Fprintf(&head, "%s:%d:%d fixed [%s] %s\n", e.File, e.Range.Line, e.Range.Column, e.Code, strings.ReplaceAll(e.Replacement, "\n", " "))
	}
	printHits(&head, r.Matches)
	if _, err := io.WriteString(out, head.String()); err != nil {
		return err
	}
	type reason struct{ code, message string }
	deferred := map[reason]int{}
	for _, d := range r.Diagnostics {
		if d.Severity == "deferred" {
			deferred[reason{d.Code, d.Message}]++
		}
	}
	repairable := 0
	printed := map[string]bool{} // Instances of a module share their findings.
	for _, d := range r.Diagnostics {
		var b strings.Builder
		fmt.Fprintf(&b, "%s:%d:%d %s [%s] %s", d.Range.File, d.Range.Line, d.Range.Column, d.Severity, d.Code, d.Message)
		if why := (reason{d.Code, d.Message}); d.Severity == "deferred" && !r.full {
			n := deferred[why]
			if n == 0 {
				continue
			}
			if deferred[why] = 0; n > 1 {
				fmt.Fprintf(&b, " (and %d more, see --level info)", n-1)
			}
		}
		b.WriteByte('\n')
		for _, extra := range detailLines(d) {
			fmt.Fprintln(&b, " ", extra)
		}
		if printed[b.String()] {
			continue
		}
		printed[b.String()] = true
		if _, err := fmt.Fprint(out, b.String()); err != nil {
			return err
		}
		if fix.Repairable(d, false) {
			repairable++
		}
	}
	hint := ""
	if repairable > 0 && len(r.Fixed) == 0 {
		hint = fmt.Sprintf(". Try tfck --fix --dry-run for %d of them", repairable)
	}
	_, err := fmt.Fprintf(out, "%d errors, %d deferred, %d suppressed%s\n", r.Errors, r.Deferred, len(r.Suppressed), hint)
	return err
}

type obj = map[string]any

func sarif(r analysis.Report) obj {
	results := []obj{}
	add := func(d analysis.Diagnostic, inSource bool) {
		level := d.Severity
		if level == "deferred" || level == "info" {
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
