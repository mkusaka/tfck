// Command tfck checks, finds and changes Terraform configurations without state.
package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"

	"github.com/mkusaka/tfck"
	"github.com/mkusaka/tfck/internal/provider"
)

func main() {
	if !slices.Contains(os.Args[1:], "lsp") {
		tuneMemory()
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// tuneMemory suits a process that lives for a moment: memory is cheaper than
// collection. With more in use, it collects as usual. A memory limit would not
// do that: a process that needs more than the limit collects all the time.
func tuneMemory() {
	if os.Getenv("GOGC") != "" {
		return
	}
	debug.SetGCPercent(400)
	type cycle struct{ _ [16]byte }
	var collected func(*cycle)
	collected = func(*cycle) { // Runs after each collection.
		live := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		if metrics.Read(live); live[0].Value.Kind() == metrics.KindUint64 && live[0].Value.Uint64() > 100<<20 {
			debug.SetGCPercent(100)
			return
		}
		runtime.SetFinalizer(new(cycle), collected)
	}
	runtime.SetFinalizer(new(cycle), collected)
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
  docs/queue.md  'docs/**/*.md'       The Terraform examples in Markdown, each by itself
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
  --provider ADDRESS[@VERSION]       With Markdown: check against this published provider (repeatable).
                                     Without a place: check its published documentation
  --offline                          Forbid provider execution
  --suppress FILE                    Apply reviewed diagnostic IDs
  --fail-on error|warn               Select the blocking severity
  --require-complete                 Exit 3 on deferred checks
  --no-cache                         Check again even if nothing has changed since the last run

Other commands
  tfck init [DIR] [--provider-source [--base REV]] [--keep-providers]
                                     Install modules and cache the schemas of the providers, without reading state.
                                     --keep-providers keeps them for --provider-validation rpc.
                                     --provider-source also downloads provider sources, including the versions locked at
                                     REV, to learn permitted values, and which changes replace a resource or change a default
  tfck schema [DIR]                  Run verified providers to fill the schema cache
  tfck affected [DIR] --base REV     List root modules that changes since REV can affect
  tfck debug [DIR]                   Print redacted intermediate results
  tfck cache clean                   Remove the results of earlier runs
  tfck type EXPR, tfck explain EXPR  Inspect an expression in the module of --root DIR
  tfck constraints TYPE.FIELD --catalog FILE, tfck catalog MANIFEST...
  tfck lsp                           Start the language server on stdio
  tfck docs [ID | CODE], tfck docs search "QUERY"
                                     Browse the documentation of this version offline
  tfck skill                         Print the skill for coding agents
  tfck version
  A directory with such a name needs ./ in front.

Exit codes: 0 clean or changed, 1 findings, or changes that --dry-run held back, 2 failure or nothing matched, 3 incomplete.`

// commands are the words that do not name a place. Each gets the arguments
// after its name.
var commands = map[string]func(args []string, out, errOut io.Writer) int{
	"init":        install,
	"schema":      cacheSchemas,
	"affected":    affected,
	"debug":       inspect("debug"),
	"type":        inspect("type"),
	"explain":     inspect("explain"),
	"constraints": constraints,
	"catalog": func(args []string, out, errOut io.Writer) int {
		if provider.GenerateCatalog(out, args...) != nil {
			return failure(errOut, "Invalid constraint manifest")
		}
		return 0
	},
	"cache":   cacheCommand,
	"lsp":     serveEditor,
	"docs":    docs,
	"skill":   func(_ []string, out, errOut io.Writer) int { return show(out, errOut, tfck.Skill) },
	"version": printVersion,
}

func printVersion(_ []string, out, errOut io.Writer) int {
	return show(out, errOut, "tfck "+version+"\n")
}

func show(out, errOut io.Writer, text string) int {
	if _, err := io.WriteString(out, text); err != nil {
		return failure(errOut, "Cannot print the text")
	}
	return 0
}

func failure(errOut io.Writer, message any) int {
	fmt.Fprintln(errOut, message)
	return 2
}

func run(args []string, out, errOut io.Writer) (exit int) {
	defer func() {
		if recover() != nil {
			exit = failure(errOut, "Internal failure. Input details redacted.")
		}
	}()
	if len(args) == 0 {
		return check(args, out, errOut)
	}
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") || args[0] == "help" {
		if args[0] == "docs" {
			return show(out, errOut, docsUsage+"\n")
		}
		return show(out, errOut, usage+"\n")
	}
	if args[0] == "--version" {
		return printVersion(nil, out, errOut)
	}
	if command, ok := commands[args[0]]; ok {
		return command(args[1:], out, errOut)
	}
	return check(args, out, errOut)
}
