// Command tfck diagnoses Terraform configurations without state.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/provider"
)

type files []string

func (f *files) String() string     { return "variable files" }
func (f *files) Set(s string) error { *f = append(*f, s); return nil }
func main()                         { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

const usage = "tfck diagnose|check|debug|type|explain|constraints|catalog|lsp [target] [--root dir] [--format text|json|sarif] [--mode symbolic|concrete] [--var-file file] [--profile compatible|strict] [--schema file] [--catalog file] [--require-complete] [--fail-on error|warning] [--suppress file] [--provider-validation rpc --provider-bin file]"

func run(args []string, out, errOut io.Writer) (exit int) {
	fail := func(msg string) int { fmt.Fprintln(errOut, msg); return 2 }
	defer func() {
		if recover() != nil {
			exit = fail("Internal failure. Input details redacted.")
		}
	}()
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(out, usage)
		return 0
	}
	command := args[0]
	switch command {
	case "catalog":
		if provider.GenerateCatalog(out, args[1:]...) != nil {
			return fail("Invalid constraint manifest")
		}
		return 0
	case "diagnose", "check", "debug", "type", "explain", "constraints", "lsp":
	default:
		return fail(usage)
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
	binary := fs.String("provider-bin", "", "trusted executable")
	offline := fs.Bool("offline", false, "forbid provider execution")
	suppress := fs.String("suppress", "", "reviewed diagnostic waivers")
	failOn := fs.String("fail-on", "error", "failure threshold")
	complete := fs.Bool("require-complete", false, "fail on incomplete checks")
	var vars files
	fs.Var(&vars, "var-file", "concrete input file")
	if fs.Parse(args) != nil || fs.NArg() > 1 || fs.NArg() > 0 && target != "" {
		return fail(usage)
	}
	if fs.NArg() == 1 {
		target = fs.Arg(0)
	}
	if *failOn != "warning" && *failOn != "error" {
		return fail(usage)
	}
	if *profile != "compatible" && *profile != "strict" || *mode != "symbolic" && *mode != "concrete" || *format != "text" && *format != "json" && *format != "sarif" {
		return fail(usage)
	}
	if *validation != "static" && *validation != "rpc" || (*validation == "rpc") != (*binary != "") || *offline && *binary != "" {
		return fail("RPC requires explicit --provider-validation rpc and --provider-bin without --offline")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	reg, err := provider.Load(*schema, *catalog)
	if err != nil {
		return fail("Cannot load schema or catalog")
	}
	defer reg.Close()
	if command == "lsp" && *binary != "" {
		return fail("LSP requires static analysis")
	}
	if *binary != "" {
		if err := reg.Attach(ctx, *binary); err != nil {
			return fail("Provider unavailable")
		}
	}
	opt := analysis.Options{Trace: command == "debug" || command == "explain" || command == "type", Root: *root, Provider: reg, Vars: vars, Strict: *profile == "strict", Concrete: *mode == "concrete" || len(vars) > 0}
	enc := json.NewEncoder(out)
	switch command {
	case "lsp":

		opt.Cache = new(analysis.SyntaxCache)
		err := lsp.ServeContext(ctx, os.Stdin, out, func(ctx context.Context, root string, files map[string][]byte) []lsp.Diagnostic {
			cfg := opt
			cfg.Root = root
			cfg.Files = files
			report, err := analysis.Analyze(ctx, cfg)
			if err != nil {
				return nil
			}
			var ds []lsp.Diagnostic
			for _, d := range report.Diagnostics {
				r := d.Range
				ds = append(ds, lsp.Diagnostic{File: r.File, Code: d.Code, Severity: d.Severity, Message: d.Message, Line: r.Line, Column: r.Column, EndLine: r.EndLine, EndColumn: r.EndColumn})
			}
			return ds
		})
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
		if enc.Encode(reg.Constraints(k, a)) != nil {
			return 2
		}
		return 0
	case "type", "explain":
		if target == "" {
			return fail(usage)
		}
		opt.Query = target
	case "debug", "diagnose", "check":
		if target != "" {
			opt.Root = target
		}
	default:
		return fail(usage)
	}
	r, err := analysis.Analyze(ctx, opt)
	if err != nil {
		return fail("Analysis unavailable. Check input files.")
	}
	if *suppress != "" && waive(&r, *suppress) != nil {
		return fail("Invalid suppression file")
	}
	switch {
	case command == "debug" || command == "explain":
		err = enc.Encode(map[string]any{"schema_version": r.Version, "nodes": r.Nodes, "query": r.Answer, "report": r})
	case command == "type":
		err = enc.Encode(r.Answer)
	case *format == "json":
		err = enc.Encode(r)
	case *format == "sarif":
		err = enc.Encode(sarif(r))
	default:
		for _, d := range r.Diagnostics {
			fmt.Fprintf(out, "%s:%d:%d %s [%s] %s\n", d.Range.File, d.Range.Line, d.Range.Column, d.Severity, d.Code, d.Message)
		}
		_, err = fmt.Fprintf(out, "%d errors, %d deferred, %d suppressed\n", r.Errors, r.Deferred, len(r.Suppressed))
	}
	if err != nil {
		return 2
	}
	if r.Errors > 0 || *failOn == "warning" && slices.ContainsFunc(r.Diagnostics, func(d analysis.Diagnostic) bool { return d.Severity == "warning" }) {
		return 1
	}
	if r.Deferred > 0 && *complete {
		return 3
	}
	return 0
}

type obj = map[string]any

func sarif(r analysis.Report) obj {
	results := []obj{}
	for _, d := range r.Diagnostics {
		level := d.Severity
		if level == "deferred" {
			level = "note"
		}
		loc := d.Range
		location := obj{"artifactLocation": obj{"uri": loc.File}, "region": obj{"startLine": loc.Line, "startColumn": loc.Column}}
		results = append(results, obj{"ruleId": d.Code, "level": level, "message": obj{"text": d.Message}, "locations": []obj{{"physicalLocation": location}}, "partialFingerprints": obj{"tfck/v1": d.ID}})
	}
	return obj{"version": "2.1.0", "runs": []obj{{"tool": obj{"driver": obj{"name": "tfck"}}, "columnKind": "unicodeCodePoints", "results": results}}}
}
