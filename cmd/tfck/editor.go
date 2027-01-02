package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/provider"
)

// serveEditor is tfck lsp.
func serveEditor(args []string, out, errOut io.Writer) int {
	s, root, operand, err := parseInspection(args)
	if err == nil && operand != "" {
		err = errors.New("LSP uses document URIs to select modules")
	}
	if err != nil {
		return failure(errOut, err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	reg, err := provider.Load(s.schema, s.catalog)
	if err != nil {
		return failure(errOut, "Cannot load schema or catalog")
	}
	defer reg.Close()
	opt := s.analysis(root, reg)
	opt.Cache = new(analysis.SyntaxCache)
	start := editorCases(opt)
	if s.rpc() {
		start = editorRPC(opt, s.schema, s.catalog, s.binaries)
	}
	analyze := func(ctx context.Context, root string, files map[string][]byte) []lsp.Diagnostic {
		return editorDiagnostics(ctx, opt, root, files)
	}
	if lsp.ServeWithProviders(ctx, os.Stdin, out, analyze, start, editorArguments(ctx, opt)) != nil {
		return failure(errOut, "LSP transport failed")
	}
	return 0
}

func editorRPC(opt analysis.Options, schema, catalog string, binaries []string) lsp.ProviderSession {
	return editorProviderSession(len(binaries) > 0, func(ctx context.Context, root string) (lsp.Analyzer, func(), []string) {
		reg, err := provider.Load(schema, catalog)
		if err != nil {
			return nil, nil, []string{"Provider validation unavailable: cannot load schema or catalog"}
		}
		var messages []string
		if root == "" {
			if err := reg.Attach(ctx, binaries...); err != nil {
				// An arbitrary executable path carries no trustworthy provider address.
				messages = append(messages, "Explicit provider unavailable: startup or schema setup failed")
			}
		} else {
			_, warnings, err := reg.AttachDiscovered(ctx, root)
			if err != nil {
				return nil, reg.Close, []string{provider.DiscoveryMessage(err)}
			}
			for _, warning := range warnings {
				messages = append(messages, provider.DiscoveryMessage(warning))
			}
		}
		cfg := opt
		cfg.Provider, cfg.Cases = reg, true
		return func(ctx context.Context, root string, files map[string][]byte) []lsp.Diagnostic {
			return editorDiagnostics(ctx, cfg, root, files)
		}, reg.Close, messages
	})
}

// editorCases adds the findings of cases in the background, after the general
// diagnostics are published.
func editorCases(opt analysis.Options) lsp.ProviderSession {
	opt.Cases = true
	return func(context.Context, func(string)) (lsp.Analyzer, func()) {
		return func(ctx context.Context, root string, files map[string][]byte) []lsp.Diagnostic {
			return editorDiagnostics(ctx, opt, root, files)
		}, func() {}
	}
}

func editorArguments(ctx context.Context, opt analysis.Options) lsp.Completer {
	return func(root string, files map[string][]byte, kind string, labels, path []string) []lsp.Argument {
		cfg := opt
		view, closeCache := opt.Provider.WithCachedSchemas(ctx, root)
		defer closeCache()
		view.WithSource(provider.LockedSourceFacts(ctx, root))
		cfg.Provider = view
		return completer(ctx, cfg)(root, files, kind, labels, path)
	}
}

func completer(ctx context.Context, opt analysis.Options) lsp.Completer {
	return func(root string, files map[string][]byte, kind string, labels, path []string) []lsp.Argument {
		cfg := opt
		cfg.Root, cfg.Files = root, files
		found := analysis.Arguments(ctx, cfg, kind, labels, path)
		out := make([]lsp.Argument, 0, len(found))
		for _, f := range found {
			out = append(out, lsp.Argument{Name: f.Name, Type: f.Type, Required: f.Required, Block: f.Block, Values: f.Values, Limit: f.Limit, Default: f.Default, Replaces: f.Replaces})
		}
		return out
	}
}

type editorProvider struct {
	lock     [sha256.Size]byte
	ready    chan struct{}
	users    sync.WaitGroup
	cancel   context.CancelFunc
	analyze  lsp.Analyzer
	close    func()
	messages []string
}

func editorProviderSession(explicit bool, attach func(context.Context, string) (lsp.Analyzer, func(), []string)) lsp.ProviderSession {
	return func(session context.Context, log func(string)) (lsp.Analyzer, func()) {
		var mu sync.Mutex
		var work sync.WaitGroup
		var logged sync.Map
		roots := map[string]*editorProvider{}
		start := func(root string, lock [sha256.Size]byte) *editorProvider {
			ctx, cancel := context.WithCancel(session)
			p := &editorProvider{lock: lock, ready: make(chan struct{}), cancel: cancel}
			work.Go(func() {
				p.analyze, p.close, p.messages = attach(ctx, root)
				close(p.ready)
			})
			return p
		}
		retire := func(p *editorProvider) {
			work.Go(func() {
				p.users.Wait()
				p.cancel()
				<-p.ready
				if p.close != nil {
					p.close()
				}
			})
		}
		if explicit {
			roots[""] = start("", [sha256.Size]byte{})
		}
		return func(ctx context.Context, root string, files map[string][]byte) []lsp.Diagnostic {
				key := root
				var lock [sha256.Size]byte
				if explicit {
					key = ""
				} else {
					// Discovery only trusts the installed package and the on-disk lockfile.
					path := filepath.Join(root, ".terraform.lock.hcl")
					if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
						if data, err := os.ReadFile(path); err == nil {
							lock = sha256.Sum256(data)
						}
					}
				}
				mu.Lock()
				if ctx.Err() != nil {
					mu.Unlock()
					return nil
				}
				p := roots[key]
				if p == nil || p.lock != lock {
					if p != nil {
						retire(p)
					}
					p = start(key, lock)
					roots[key] = p
				}
				p.users.Add(1)
				mu.Unlock()
				defer p.users.Done()
				select {
				case <-ctx.Done():
					return nil
				case <-p.ready:
				}
				if ctx.Err() != nil {
					return nil
				}
				for _, message := range p.messages {
					if _, seen := logged.LoadOrStore(message, true); !seen {
						log(message)
					}
				}
				if p.analyze == nil {
					return nil
				}
				return p.analyze(ctx, root, files)
			}, func() {
				for _, p := range roots {
					retire(p)
				}
				work.Wait()
			}
	}
}

// Evaluate each unselected environment independently. Only its own input
// diagnostics belong in the preview; sibling files keep the selected context.
func editorDiagnostics(ctx context.Context, opt analysis.Options, root string, files map[string][]byte) []lsp.Diagnostic {
	opt.Root, opt.Files, opt.FixSources = root, files, true
	opt.IgnoreEnvironment = opt.IgnoreEnvironment || !opt.Concrete
	view, closeCache := opt.Provider.WithCachedSchemas(ctx, root)
	defer closeCache()
	opt.Provider = view
	// A successful empty result replaces the static set; nil means no pass.
	ds := []lsp.Diagnostic{}
	// Report a condition of the whole root once per open configuration file.
	notice := func(code, severity, message string) {
		for _, name := range slices.Sorted(maps.Keys(files)) {
			if filepath.Base(name) != name || files[name] == nil || lsp.IsInput(name) {
				continue
			}
			ds = append(ds, lsp.Diagnostic{File: name, Code: code, Severity: severity, Certainty: "unknown",
				Message: message, ID: fmt.Sprintf("%x", sha256.Sum256([]byte(code+"/"+name)))[:24],
				Line: 1, Column: 1, EndLine: 1, EndColumn: 1})
		}
	}
	rules, err := analysis.ReadRules(root)
	if err != nil {
		notice("TFCK_CONFIG", "warning", err.Error()+". Showing default levels.")
	}
	opt.Rules = rules
	duplicate := false
	collect := func(cfg analysis.Options, include func(string) bool) {
		report, err := analysis.Analyze(ctx, cfg)
		if errors.Is(err, provider.ErrDuplicateProvider) {
			duplicate = true
			return
		}
		if err != nil && ctx.Err() == nil && cfg.Concrete && include == nil {
			// Losing a selected input during a rename must not clear independent findings.
			cfg.Vars = nil
			cfg.Concrete = false
			report, err = analysis.Analyze(ctx, cfg)
			if err == nil {
				notice("TFCK_INPUT_UNAVAILABLE", "deferred", "Input file unavailable. Showing symbolic diagnostics.")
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
			if call := d.ModuleCall; call.File != "" {
				diag.ModuleCall = lsp.Location{File: call.File, Line: call.Line, Column: call.Column, EndLine: call.EndLine, EndColumn: call.EndColumn}
				diag.ModuleSource = report.Sources[r.File]
			}
			for _, other := range d.Related {
				diag.Related = append(diag.Related, lsp.Location{File: other.File, Line: other.Line, Column: other.Column, EndLine: other.EndLine, EndColumn: other.EndColumn})
			}
			ds = append(ds, diag)
		}
	}
	collect(opt, nil)
	if duplicate {
		return nil
	}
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
