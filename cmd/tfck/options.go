package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/fix"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/pattern"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/selector"
)

type files []string

func (f *files) String() string     { return "" }
func (f *files) Set(s string) error { *f = append(*f, s); return nil }

// settings are the options of every command that analyzes a root.
type settings struct {
	format, mode, profile, schema, catalog, validation, failOn string
	offline, requireComplete                                   bool
	vars, binaries, releases                                   files
	documents                                                  bool // The places are Markdown pages.
}

func (s *settings) register(fs *flag.FlagSet) {
	fs.SetOutput(io.Discard)
	fs.StringVar(&s.format, "format", "text", "")
	fs.StringVar(&s.mode, "mode", "symbolic", "")
	fs.StringVar(&s.profile, "profile", "compatible", "")
	fs.StringVar(&s.schema, "schema", "", "")
	fs.StringVar(&s.catalog, "catalog", "", "")
	fs.StringVar(&s.validation, "provider-validation", "static", "")
	fs.StringVar(&s.failOn, "fail-on", "error", "")
	fs.BoolVar(&s.offline, "offline", false, "")
	fs.BoolVar(&s.requireComplete, "require-complete", false, "")
	fs.Var(&s.vars, "var-file", "")
	fs.Var(&s.binaries, "provider-bin", "")
	fs.Var(&s.releases, "provider", "")
}

func (s *settings) rpc() bool { return s.validation == "rpc" }

// keepsResults leaves out options with inputs that place does not cover, such as
// other files, the environment or a running provider.
func (s *settings) keepsResults() bool {
	return s.mode == "symbolic" && len(s.vars) == 0 && s.schema == "" && s.catalog == "" && !s.rpc()
}

func (s *settings) check(formats string) error {
	err := errors.Join(
		oneOf("format", s.format, formats), oneOf("mode", s.mode, "symbolic concrete"), oneOf("profile", s.profile, "compatible strict"),
		oneOf("provider-validation", s.validation, "static rpc"), oneOf("fail-on", s.failOn, "warn error"))
	if err == nil && (!s.rpc() && !s.documents && len(s.binaries) > 0 || s.rpc() && s.offline) {
		err = errors.New("RPC requires explicit --provider-validation rpc without --offline")
	}
	if err == nil && !s.documents && len(s.releases) > 0 {
		err = errors.New("--provider names the provider of Markdown pages. A configuration has a lockfile")
	}
	return err
}

func oneOf(name, value, allowed string) error {
	if slices.Contains(strings.Fields(allowed), value) {
		return nil
	}
	return fmt.Errorf("--%s accepts %s", name, strings.ReplaceAll(allowed, " ", ", "))
}

func (s *settings) analysis(root string, reg *provider.Registry) analysis.Options {
	return analysis.Options{Root: root, Provider: reg, Vars: s.vars, Strict: s.profile == "strict", Concrete: s.mode == "concrete" || len(s.vars) > 0}
}

// options prepares the analysis of one root. The returned function releases
// the provider schemas.
func (s *settings) options(ctx context.Context, root string, errOut io.Writer) (analysis.Options, func(), error) {
	reg, err := provider.Load(s.schema, s.catalog)
	if err != nil {
		return analysis.Options{}, nil, errors.New("Cannot load schema or catalog")
	}
	release := reg.Close
	fail := func(err error) (analysis.Options, func(), error) {
		release()
		return analysis.Options{}, nil, err
	}
	switch {
	case !s.rpc():
		view, closeCache := reg.WithCachedSchemas(ctx, root)
		view.WithSource(provider.LockedSourceFacts(ctx, root))
		release = func() { closeCache(); reg.Close() }
		reg = view
	case len(s.binaries) > 0:
		if reg.Attach(ctx, s.binaries...) != nil {
			return fail(errors.New("Provider unavailable"))
		}
	default:
		_, warnings, err := reg.AttachDiscovered(ctx, root)
		if err != nil {
			return fail(errors.New(provider.DiscoveryMessage(err)))
		}
		for _, warning := range warnings {
			fmt.Fprintln(errOut, warning)
		}
	}
	opt := s.analysis(root, reg)
	if opt.Rules, err = analysis.ReadRules(root); err != nil {
		return fail(err)
	}
	return opt, release, nil
}

// request is what the main command was asked to do.
type request struct {
	settings
	pattern, kind, strictness, level, suppress, base string
	rewrite, rename, move, unfinished                string
	unsafe, dryRun, noCache                          bool

	places   []string
	position string
	selected lsp.Query
	limited  bool   // The code is selected, not only the place.
	complete bool   // Suggest what can follow instead.
	action   string // --fix, --rewrite, --rename, --delete, --move or nothing.
	reasons  map[string]string
	fixed    []fix.Edit

	out, errOut io.Writer
}

var actions = []string{"fix", "rewrite", "rename", "delete", "move"}

func parseRequest(args []string) (*request, error) {
	r := &request{}
	fs := flag.NewFlagSet("tfck", flag.ContinueOnError)
	r.register(fs)
	for name, at := range map[string]*string{"pattern": &r.pattern, "p": &r.pattern, "kind": &r.kind, "k": &r.kind, "strictness": &r.strictness, "level": &r.level,
		"rewrite": &r.rewrite, "r": &r.rewrite, "rename": &r.rename, "move": &r.move, "complete": &r.unfinished, "suppress": &r.suppress, "base": &r.base} {
		fs.StringVar(at, name, "", "")
	}
	fs.BoolVar(&r.unsafe, "unsafe", false, "")
	fs.BoolVar(&r.dryRun, "dry-run", false, "")
	fs.BoolVar(&r.noCache, "no-cache", false, "")
	switches := map[string]*bool{"fix": fs.Bool("fix", false, ""), "delete": fs.Bool("delete", false, "")}
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		text := fs.Arg(0)
		args = fs.Args()[1:]
		if _, position := lsp.ParsePosition(text); !position {
			r.places = append(r.places, text)
		} else if r.position != "" {
			return nil, errors.New("give one position at a time")
		} else {
			r.position = text
		}
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for short, name := range map[string]string{"p": "pattern", "k": "kind", "r": "rewrite"} {
		given[name] = given[name] || given[short]
	}
	r.documents = slices.ContainsFunc(r.places, isDocument) || len(r.places) == 0 && len(r.releases) > 0
	if err := r.check("text json sarif github"); err != nil {
		return nil, err
	}
	for _, o := range [][3]string{{"level", r.level, "info warn error"}, {"strictness", r.strictness, "smart relaxed"}} {
		if given[o[0]] {
			if err := oneOf(o[0], o[1], o[2]); err != nil {
				return nil, err
			}
		}
	}
	selections := 0
	for _, yes := range []bool{given["pattern"], given["kind"], r.position != ""} {
		if yes {
			selections++
		}
	}
	r.limited, r.complete = selections > 0, given["complete"]
	var err error
	switch {
	case selections > 1:
		return nil, errors.New("give one of a pattern with -p, a selector with -k, or FILE:LINE:COLUMN")
	case given["pattern"]:
		r.selected.Pattern, err = pattern.Parse(r.pattern)
	case given["kind"]:
		r.selected.Selector, err = selector.Parse(r.kind)
	case r.position != "":
		r.selected, _ = lsp.ParsePosition(r.position)
	default:
		r.selected.All = true
	}
	if err != nil {
		return nil, err
	}
	if given["strictness"] {
		if !given["pattern"] {
			return nil, errors.New("--strictness applies to -p")
		}
		r.selected.Pattern.Exact = r.strictness == "relaxed"
	}
	for _, name := range actions {
		if given[name] && (switches[name] == nil || *switches[name]) {
			if r.action != "" {
				return nil, fmt.Errorf("use --%s and --%s one after the other", r.action, name)
			}
			r.action = name
		}
	}
	switch {
	case r.complete && (r.action != "" || given["pattern"] || given["kind"] || len(r.places) > 1 || r.position != "" && len(r.places) > 0):
		return nil, errors.New("--complete takes one directory or FILE:LINE:COLUMN, and no other selection or action")
	case r.action == "rewrite" && !given["pattern"]:
		return nil, errors.New("--rewrite needs a pattern with -p. Use --rename to change names")
	case (r.action == "rename" || r.action == "delete") && !r.limited:
		return nil, errors.New("--" + r.action + " needs -p, -k or FILE:LINE:COLUMN")
	case r.action == "move" && (r.limited || len(r.places) != 1):
		return nil, errors.New("--move needs the one path to move")
	case r.dryRun && r.action == "":
		return nil, errors.New("--dry-run needs --fix, --rewrite, --rename, --delete or --move")
	case r.unsafe && r.action != "fix":
		return nil, errors.New("--unsafe needs --fix")
	case r.format != "text" && r.format != "json" && (r.dryRun || r.action != "" && r.action != "fix"):
		return nil, errors.New("changes are printed as text or json")
	}
	if r.level == "" {
		r.level = "warn"
		if r.limited {
			r.level = "info"
		}
	}
	return r, nil
}

// correction names the option that a wrong one was probably meant to be.
func correction(err error) string {
	wrong, ok := strings.CutPrefix(err.Error(), "flag provided but not defined: -")
	if !ok || len(wrong) < 3 {
		return ""
	}
	var names []string
	for name := range strings.FieldsSeq(usage) {
		if name, ok := strings.CutPrefix(strings.Trim(name, "[],."), "--"); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	best, _ := provider.ClosestMatch(strings.TrimPrefix(wrong, "-"), slices.Compact(names))
	if best == "" {
		return ""
	}
	return ". Did you mean --" + best + "?"
}
