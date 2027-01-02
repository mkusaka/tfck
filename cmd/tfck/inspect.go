package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/provider"
)

// parseInspection reads one operand before, between or after the options.
func parseInspection(args []string) (s settings, root, operand string, err error) {
	fs := flag.NewFlagSet("tfck", flag.ContinueOnError)
	s.register(fs)
	fs.StringVar(&root, "root", ".", "")
	var operands []string
	for {
		if err = fs.Parse(args); err != nil {
			return s, "", "", fmt.Errorf("%w%s\nSee tfck --help", err, correction(err))
		}
		if fs.NArg() == 0 {
			break
		}
		operands = append(operands, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if err = s.check("text json"); err == nil && len(operands) > 1 {
		err = errors.New("give one expression or directory. Quote an expression")
	}
	if err != nil {
		return s, "", "", fmt.Errorf("%w\nSee tfck --help", err)
	}
	return s, root, strings.Join(operands, ""), nil
}

// inspect prints what the analysis knows, as JSON.
func inspect(command string) func([]string, io.Writer, io.Writer) int {
	return func(args []string, out, errOut io.Writer) int {
		s, root, operand, err := parseInspection(args)
		if err != nil {
			return failure(errOut, err)
		}
		if command == "debug" && operand != "" {
			root, operand = operand, ""
		} else if command != "debug" && operand == "" {
			return failure(errOut, "tfck "+command+" needs an expression\nSee tfck --help")
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		opt, release, err := s.options(ctx, root, errOut)
		if err != nil {
			return failure(errOut, err)
		}
		defer release()
		opt.Trace, opt.Query = true, operand
		r, err := analysis.Analyze(ctx, opt)
		if errors.Is(err, provider.ErrDuplicateProvider) {
			return failure(errOut, "Provider unavailable")
		}
		if err != nil {
			return failure(errOut, "Analysis unavailable. Check input files.")
		}
		var answer any = map[string]any{"schema_version": r.Version, "nodes": r.Nodes, "query": r.Answer, "report": r}
		if command == "type" {
			answer = r.Answer
		}
		err = json.NewEncoder(out).Encode(answer)
		warnings := slices.ContainsFunc(r.Diagnostics, func(d analysis.Diagnostic) bool { return d.Severity == "warning" })
		return reportExit(err != nil, r.Errors > 0, warnings, s.failOn == "warn", r.Deferred > 0, s.requireComplete)
	}
}

func constraints(args []string, out, errOut io.Writer) int {
	s, root, operand, err := parseInspection(args)
	if err != nil {
		return failure(errOut, err)
	}
	resource, attribute, ok := strings.CutLast(operand, ".")
	if !ok || resource == "" || attribute == "" {
		return failure(errOut, "Expected resource.attribute")
	}
	reg, err := provider.Load(s.schema, s.catalog)
	if err != nil {
		return failure(errOut, "Cannot load schema or catalog")
	}
	defer reg.Close()
	rules, ok := analysis.LockedConstraints(s.analysis(root, reg), resource, attribute)
	if !ok {
		return failure(errOut, "Provider catalog unavailable for this lockfile")
	}
	if json.NewEncoder(out).Encode(rules) != nil {
		return 2
	}
	return 0
}
