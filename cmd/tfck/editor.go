package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
)

// Evaluate each unselected environment independently. Only its own input
// diagnostics belong in the preview; sibling files keep the selected context.
func editorDiagnostics(ctx context.Context, opt analysis.Options, root string, files map[string][]byte) []lsp.Diagnostic {
	opt.Root, opt.Files = root, files
	var ds []lsp.Diagnostic
	collect := func(cfg analysis.Options, include func(string) bool) {
		report, err := analysis.Analyze(ctx, cfg)
		if err != nil && ctx.Err() == nil && cfg.Concrete && include == nil {
			// Losing a selected input during a rename must not clear independent findings.
			cfg.Vars = nil
			cfg.Concrete = false
			report, err = analysis.Analyze(ctx, cfg)
			if err == nil {
				for _, name := range slices.Sorted(maps.Keys(files)) {
					if filepath.Base(name) != name || files[name] == nil || lsp.IsInput(name) {
						continue
					}
					ds = append(ds, lsp.Diagnostic{File: name, Code: "TFCK_INPUT_UNAVAILABLE", Severity: "deferred", Certainty: "unknown",
						Message: "Input file unavailable. Showing symbolic diagnostics.", ID: fmt.Sprintf("%x", sha256.Sum256([]byte("TFCK_INPUT_UNAVAILABLE/"+name)))[:24],
						Line: 1, Column: 1, EndLine: 1, EndColumn: 1})
				}
			}
		}
		if err != nil {
			return
		}
		for _, d := range report.Diagnostics {
			r := d.Range
			if include != nil && !include(r.File) {
				continue
			}
			diag := lsp.Diagnostic{
				File: r.File, Code: d.Code, Severity: d.Severity, Message: d.Message,
				Line: r.Line, Column: r.Column, EndLine: r.EndLine, EndColumn: r.EndColumn,
				ID: d.ID, Certainty: d.Certainty, Address: d.Address, Provider: d.Provider, ProviderVersion: d.ProviderVersion,
				Expected: d.Expected, Actual: d.Actual, Suggestion: d.Suggestion, ProviderMessage: d.ProviderMessage,
				LinkInput: lsp.CanLinkInput(root, r.File, cfg.Vars, cfg.Concrete),
			}
			for _, other := range d.Related {
				diag.Related = append(diag.Related, lsp.Location{File: other.File, Line: other.Line, Column: other.Column, EndLine: other.EndLine, EndColumn: other.EndColumn})
			}
			ds = append(ds, diag)
		}
	}
	collect(opt, nil)
	auto := false
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if ctx.Err() != nil {
			return nil
		}
		if filepath.Base(name) != name || files[name] == nil || !lsp.IsInput(name) || lsp.CanLinkInput(root, name, opt.Vars, opt.Concrete) {
			continue
		}
		if lsp.CanLinkInput(root, name, nil, true) {
			auto = true
			continue
		}
		cfg := opt
		cfg.Concrete = true
		cfg.Vars = []string{name}
		collect(cfg, func(file string) bool { return file == name })
	}
	if auto {
		cfg := opt
		cfg.Concrete = true
		cfg.Vars = nil
		collect(cfg, func(file string) bool { return files[file] != nil && lsp.CanLinkInput(root, file, nil, true) })
	}
	return ds
}
