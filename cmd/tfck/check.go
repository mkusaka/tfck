package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/fix"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/pattern"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/mkusaka/tfck/internal/selector"
)

// request holds the options of the main command.
type request struct {
	text map[string]*string
	flag map[string]*bool

	vars, binaries files
	places         []string
	position       string
	selected       lsp.Query
	limited        bool   // The code is selected, not only the place.
	complete       bool   // Suggest what can follow instead.
	action         string // --fix, --rewrite, --rename, --delete, --move or nothing.
	reasons        map[string]string
	fixed          []fix.Edit
	out, errOut    io.Writer
}

func (r *request) get(name string) string { return *r.text[name] }

var actions = []string{"fix", "rewrite", "rename", "delete", "move"}

func parseRequest(args []string) (*request, error) {
	r := &request{text: map[string]*string{}, flag: map[string]*bool{}}
	fs := flag.NewFlagSet("tfck", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for name, value := range map[string]string{"pattern": "", "kind": "", "strictness": "", "level": "", "rewrite": "", "rename": "", "move": "", "format": "text", "mode": "symbolic",
		"profile": "compatible", "schema": "", "catalog": "", "provider-validation": "static", "suppress": "", "complete": "", "fail-on": "error", "base": ""} {
		r.text[name] = fs.String(name, value, "")
	}
	for short, name := range map[string]string{"p": "pattern", "k": "kind", "r": "rewrite"} {
		fs.StringVar(r.text[name], short, "", "")
	}
	for _, name := range []string{"fix", "unsafe", "delete", "dry-run", "offline", "require-complete"} {
		r.flag[name] = fs.Bool(name, false, "")
	}
	fs.Var(&r.vars, "var-file", "")
	fs.Var(&r.binaries, "provider-bin", "")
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
	for name, allowed := range map[string]string{"level": "info warn error", "format": "text json sarif github", "mode": "symbolic concrete", "profile": "compatible strict",
		"provider-validation": "static rpc", "fail-on": "warn error", "strictness": "smart relaxed"} {
		if (given[name] || r.get(name) != "") && !slices.Contains(strings.Fields(allowed), r.get(name)) {
			return nil, fmt.Errorf("--%s accepts %s", name, strings.ReplaceAll(allowed, " ", ", "))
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
		r.selected.Pattern, err = pattern.Parse(r.get("pattern"))
	case given["kind"]:
		r.selected.Selector, err = selector.Parse(r.get("kind"))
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
		r.selected.Pattern.Exact = r.get("strictness") == "relaxed"
	}
	for _, name := range actions {
		if given[name] && (r.flag[name] == nil || *r.flag[name]) {
			if r.action != "" {
				return nil, fmt.Errorf("use --%s and --%s one after the other", r.action, name)
			}
			r.action = name
		}
	}
	rpc := r.get("provider-validation") == "rpc"
	switch {
	case r.complete && (r.action != "" || given["pattern"] || given["kind"] || len(r.places) > 1 || r.position != "" && len(r.places) > 0):
		return nil, errors.New("--complete takes one directory or FILE:LINE:COLUMN, and no other selection or action")
	case r.action == "rewrite" && !given["pattern"]:
		return nil, errors.New("--rewrite needs a pattern with -p. Use --rename to change names")
	case (r.action == "rename" || r.action == "delete") && !r.limited:
		return nil, errors.New("--" + r.action + " needs -p, -k or FILE:LINE:COLUMN")
	case r.action == "move" && (r.limited || len(r.places) != 1):
		return nil, errors.New("--move needs the one path to move")
	case *r.flag["dry-run"] && r.action == "":
		return nil, errors.New("--dry-run needs --fix, --rewrite, --rename, --delete or --move")
	case *r.flag["unsafe"] && r.action != "fix":
		return nil, errors.New("--unsafe needs --fix")
	case r.get("format") != "text" && r.get("format") != "json" && (*r.flag["dry-run"] || r.action != "" && r.action != "fix"):
		return nil, errors.New("changes are printed as text or json")
	case !rpc && len(r.binaries) > 0 || rpc && *r.flag["offline"]:
		return nil, errors.New("RPC requires explicit --provider-validation rpc without --offline")
	}
	if r.get("level") == "" {
		*r.text["level"] = "warn"
		if r.limited {
			*r.text["level"] = "info"
		}
	}
	return r, nil
}

// correction names the option that a wrong one was probably meant to be.
func correction(err error) string {
	wrong, ok := strings.CutPrefix(err.Error(), "flag provided but not defined: -")
	if !ok {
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

// check looks at the selected code or changes it.
func check(args []string, out, errOut io.Writer) int {
	fail := func(err error) int { fmt.Fprintln(errOut, err); return 2 }
	r, err := parseRequest(args)
	if err != nil {
		return fail(fmt.Errorf("%w%s\nSee tfck --help", err, correction(err)))
	}
	r.out, r.errOut = out, errOut
	if r.reasons, err = readWaivers(r.get("suppress")); err != nil {
		return fail(errors.New("Invalid suppression file"))
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	where, err := newArea(r.places, r.selected.File)
	if err != nil {
		return fail(err)
	}
	open := func() *lsp.Workspace {
		return lsp.OpenWorkspace(ctx, where.cwd, where.allDirs(), where.modules(), where.covers)
	}
	if r.complete {
		return r.suggest(ctx, open(), where)
	}
	switch r.action {
	case "rewrite", "rename", "delete", "move":
		return r.change(open(), where)
	case "fix":
		if exit, done := r.fix(ctx, open(), where); done {
			return exit
		}
	}
	return r.report(ctx, open(), where)
}

// suggest lists what can follow unfinished code.
func (r *request) suggest(ctx context.Context, w *lsp.Workspace, where *area) int {
	fail := func(err error) int { fmt.Fprintln(r.errOut, err); return 2 }
	dir := where.cwd
	if len(where.places) == 1 && where.places[0].isDir {
		dir = where.places[0].path
	}
	if r.position != "" {
		path, err := filepath.Abs(r.selected.File)
		if err != nil {
			return fail(err)
		}
		dir = filepath.Dir(path)
	}
	// A called module has no lockfile of its own, and uses that of a root.
	locked := dir
	for _, root := range append([]string{dir}, where.roots([]string{dir})...) {
		if _, err := os.Stat(filepath.Join(root, ".terraform.lock.hcl")); err == nil {
			locked = root
			break
		}
	}
	opt, release, err := r.options(ctx, locked)
	if err != nil {
		return fail(err)
	}
	defer release()
	found, err := w.Complete(r.selected, dir, r.get("complete"), completer(ctx, opt))
	if err != nil {
		return fail(err)
	}
	if r.get("format") == "json" {
		err = r.encode(found)
	} else {
		var b strings.Builder
		for _, c := range found {
			line := []string{c.Text}
			for _, text := range []string{c.Detail, strings.ReplaceAll(c.Docs, "\n", "; ")} {
				if text != "" {
					line = append(line, text)
				}
			}
			if c.Declared != nil {
				line = append(line, c.Declared.String())
			}
			b.WriteString(strings.Join(line, "\t") + "\n")
		}
		_, err = io.WriteString(r.out, b.String())
	}
	if err != nil {
		return fail(errors.New("Cannot print suggestions"))
	}
	return 0
}

func (r *request) encode(v any) error {
	enc := json.NewEncoder(r.out)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func (r *request) change(w *lsp.Workspace, where *area) int {
	fail := func(err error) int { fmt.Fprintln(r.errOut, err); return 2 }
	var changes lsp.Changes
	var err error
	switch r.action {
	case "rewrite":
		changes, err = w.Rewrite(r.selected, r.get("rewrite"))
	case "rename":
		changes, err = w.Rename(r.selected, r.get("rename"))
	case "delete":
		changes, err = w.Delete(r.selected)
	default:
		to := r.get("move")
		if !filepath.IsAbs(to) {
			to = filepath.Join(where.cwd, to)
		}
		changes, err = w.Move(where.places[0].path, filepath.Clean(to))
	}
	if err != nil {
		return fail(err)
	}
	dry := *r.flag["dry-run"]
	if !dry {
		if err := changes.Write(); err != nil {
			return fail(err)
		}
	}
	if r.get("format") == "json" {
		err = r.encode(changes)
	} else {
		err = printChanges(r.out, changes)
	}
	if err != nil {
		return fail(errors.New("Cannot print changes"))
	}
	if n := len(changes.Skipped); n > 0 {
		fmt.Fprintf(r.errOut, "%d left alone, since the pattern does not mention everything in them (add $$$), such as %s\n", n, changes.Skipped[0])
	}
	if dry && (len(changes.Edits) > 0 || changes.From != "") {
		return 1
	}
	return 0
}

// options prepares the analysis of one root. The returned function releases
// the provider schemas.
func (r *request) options(ctx context.Context, root string) (analysis.Options, func(), error) {
	reg, err := provider.Load(r.get("schema"), r.get("catalog"))
	if err != nil {
		return analysis.Options{}, nil, errors.New("Cannot load schema or catalog")
	}
	release := reg.Close
	if r.get("provider-validation") != "rpc" {
		view, closeCache := reg.WithCachedSchemas(ctx, root)
		view.WithSource(provider.LockedSourceFacts(ctx, root))
		release = func() { closeCache(); reg.Close() }
		reg = view
	} else if len(r.binaries) > 0 {
		if reg.Attach(ctx, r.binaries...) != nil {
			release()
			return analysis.Options{}, nil, errors.New("Provider unavailable")
		}
	} else {
		_, warnings, err := reg.AttachDiscovered(ctx, root)
		if err != nil {
			release()
			return analysis.Options{}, nil, errors.New(provider.DiscoveryMessage(err))
		}
		for _, warning := range warnings {
			fmt.Fprintln(r.errOut, warning)
		}
	}
	opt := analysis.Options{Root: root, Provider: reg, Vars: r.vars, Strict: r.get("profile") == "strict", Concrete: r.get("mode") == "concrete" || len(r.vars) > 0}
	if opt.Rules, err = analysis.ReadRules(root); err != nil {
		release()
		return opt, nil, err
	}
	return opt, release, nil
}

// waived reports whether a finding was reviewed. A waiver is pinned to an
// exact fingerprint. Incomplete checks cannot be waived.
func (r *request) waived(where *area, root string, d analysis.Diagnostic) bool {
	_, ok := r.reasons[findingID(where, root, d.ID)]
	return ok && d.Suppressible()
}

// findingID tells the same finding in two roots apart.
func findingID(where *area, root, id string) string {
	rel, err := filepath.Rel(where.top, root)
	if err != nil || rel == "." {
		return id
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(rel)+"\x00"+id)))[:24]
}

// named returns the one root that variable files apply to.
func (r *request) named(where *area, roots []string) ([]string, error) {
	if len(r.vars) == 0 {
		return roots, nil
	}
	if len(where.places) != 1 || !where.places[0].isDir || where.dirs[where.places[0].path] == nil {
		return nil, errors.New("--var-file needs the directory of one root module")
	}
	return []string{where.places[0].path}, nil
}

func (r *request) fix(ctx context.Context, w *lsp.Workspace, where *area) (exit int, done bool) {
	fail := func(err error) (int, bool) { fmt.Fprintln(r.errOut, err); return 2, true }
	var selection lsp.Selection
	if r.limited {
		var err error
		if selection, err = w.Select(r.selected, false); err != nil {
			return fail(err)
		}
	}
	modules, err := r.named(where, where.modules())
	if err != nil {
		return fail(err)
	}
	edits := []fix.Edit{}
	planned := map[string]bool{} // By the plan of a module above, when nothing is written.
	for _, root := range modules {
		opt, release, err := r.options(ctx, root)
		if err != nil {
			return fail(err)
		}
		absolute := func(file string) string { return filepath.Join(root, filepath.FromSlash(file)) }
		name := func(file string) string { return where.display(absolute(file)) }
		limit := fix.Limit{Name: name, Once: r.limited, Keep: func(d analysis.Diagnostic) bool {
			path := absolute(d.Range.File)
			switch {
			case r.waived(where, root, d):
				return false
			case r.limited && !overlaps(selection, path, d.Range):
				return false
			case strings.HasPrefix(d.Range.File, "../"):
				// The plan only says what it skips. Named modules have a plan of their own.
				return !r.limited && !where.covers(path)
			}
			return where.covers(path) && !planned[path]
		}}
		plan, err := fix.Plan(ctx, opt, *r.flag["unsafe"], limit, r.errOut)
		release()
		if err != nil {
			return fail(errors.New("Fix analysis unavailable. Check input files."))
		}
		for _, e := range plan.Edits {
			planned[absolute(e.File)] = *r.flag["dry-run"]
			e.File, e.ID = name(e.File), findingID(where, root, e.ID)
			edits = append(edits, e)
		}
		if !*r.flag["dry-run"] {
			err = plan.Write(ctx, root)
		} else if r.get("format") == "text" {
			err = plan.Diff(r.out, name)
		}
		if err != nil {
			return fail(err)
		}
	}
	r.fixed = edits
	if !*r.flag["dry-run"] {
		return 0, false
	}
	if r.get("format") == "json" {
		if err := r.encode(edits); err != nil {
			return fail(errors.New("Cannot print fixes"))
		}
	}
	return min(len(edits), 1), true
}

func overlaps(s lsp.Selection, path string, at analysis.Location) bool {
	return s.Overlaps(path, at.Line, at.Column, at.EndLine, at.EndColumn)
}

// jsonReport is what --format json prints.
type jsonReport struct {
	analysis.Report
	Matches []lsp.Hit  `json:"matches,omitempty"`
	Fixed   []fix.Edit `json:"fixed,omitempty"`
	full    bool       // List every place of a check that was not performed.
}

func (r *request) report(ctx context.Context, w *lsp.Workspace, where *area) int {
	fail := func(err error) int { fmt.Fprintln(r.errOut, err); return 2 }
	level := r.get("level")
	modules := where.modules()
	var selection lsp.Selection
	if r.limited || level == "info" {
		var err error
		if selection, err = w.Select(r.selected, level == "info"); err != nil && (r.limited || ctx.Err() != nil) {
			return fail(err)
		}
	}
	if r.limited {
		modules = selection.Dirs
	}
	roots, err := r.named(where, where.roots(modules))
	if err != nil {
		return fail(err)
	}
	base := ""
	if rev := r.get("base"); rev != "" {
		dir, cleanup, err := baseRoot(ctx, where.top, rev)
		defer cleanup()
		if err != nil {
			return fail(err)
		}
		base = dir
	}
	reports, errs := make([]analysis.Report, len(roots)), make([]error, len(roots))
	unused := sync.OnceValue(func() map[string]map[string]string {
		out := map[string]map[string]string{}
		for dir, found := range w.Unused() {
			if resolved, err := filepath.EvalSymlinks(dir); err == nil {
				dir = resolved
			}
			out[dir] = found
		}
		return out
	})
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, min(4, runtime.GOMAXPROCS(0))))
	if r.get("provider-validation") == "rpc" {
		slots = make(chan struct{}, 1)
	}
	for i, root := range roots {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			defer func() {
				if recover() != nil {
					errs[i] = errors.New("Internal failure. Input details redacted.")
				}
			}()
			opt, release, err := r.options(ctx, root)
			if err != nil {
				errs[i] = err
				return
			}
			defer release()
			opt.Cases = true
			if wanted := opt.Rules["TFCK_UNUSED"]; wanted != "off" && (wanted != "" || level == "info") {
				opt.Unused = unused()
			}
			if rel, err := filepath.Rel(where.top, root); base != "" && err == nil && filepath.IsLocal(rel) {
				opt.Base = filepath.Join(base, rel)
				opt.Source, opt.BaseSource = provider.LockedSourceFacts(ctx, root), provider.LockedSourceFacts(ctx, opt.Base)
			}
			reports[i], errs[i] = analysis.Analyze(ctx, opt)
			if errs[i] != nil && errs[i] != provider.ErrDuplicateProvider {
				errs[i] = errors.New("Analysis unavailable. Check input files.")
			} else if errs[i] != nil {
				errs[i] = errors.New("Provider unavailable")
			}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			if len(roots) > 1 {
				err = fmt.Errorf("%s: %w", where.display(roots[i]), err)
			}
			return fail(err)
		}
	}
	if len(roots) > 1 {
		var names []string
		for _, root := range roots {
			if rel, err := filepath.Rel(where.top, root); err == nil {
				names = append(names, filepath.ToSlash(rel))
			}
		}
		between, err := analysis.CheckRepository(ctx, where.top, names)
		if err != nil {
			return fail(errors.New("Analysis unavailable. Check input files."))
		}
		roots, reports = append(roots, where.top), append(reports, between)
	}
	merged := analysis.Report{Version: "1.0", Diagnostics: []analysis.Diagnostic{}}
	seen, hidden := map[string]bool{}, map[string]bool{}
	origin := map[string]int{} // The root of each finding.
	for i, report := range reports {
		root := roots[i]
		relevant := func(d analysis.Diagnostic) bool {
			path := filepath.Join(root, filepath.FromSlash(d.Range.File))
			if r.limited {
				return overlaps(selection, path, d.Range)
			}
			// What a module does wrong for a root concerns that root as well.
			return i < len(errs) && where.covers(root) || where.covers(path)
		}
		found := map[string]bool{}
		add := func(to []analysis.Diagnostic, ds []analysis.Diagnostic) []analysis.Diagnostic {
			for _, d := range ds {
				if !relevant(d) {
					continue
				}
				waived := r.waived(where, root, d)
				d.ID = findingID(where, root, d.ID)
				if waived {
					hidden[d.ID] = true
					continue
				}
				relocate(where, root, &d)
				// Roots that share a module repeat its findings.
				key := fmt.Sprint(d.Range, d.Code, d.Severity, d.Message)
				found[key] = true
				if !seen[key] {
					origin[d.ID] = i
					to = append(to, d)
				}
			}
			return to
		}
		merged.Diagnostics = add(merged.Diagnostics, report.Diagnostics)
		merged.InSource = add(merged.InSource, report.InSource)
		maps.Copy(seen, found)
		if !r.limited {
			for _, id := range report.Suppressed {
				hidden[findingID(where, root, id)] = true
			}
		}
	}
	merged.Suppressed = sortedKeys(hidden)
	slices.SortStableFunc(merged.Diagnostics, func(a, b analysis.Diagnostic) int {
		return cmp.Or(cmp.Compare(a.Range.File, b.Range.File), cmp.Compare(a.Range.Line, b.Range.Line), cmp.Compare(a.Range.Column, b.Range.Column))
	})
	warnings := false
	for _, d := range merged.Diagnostics {
		switch d.Severity {
		case "error":
			merged.Errors++
		case "deferred":
			merged.Deferred++
		case "warning":
			warnings = true
		}
	}
	merged.Diagnostics = slices.DeleteFunc(merged.Diagnostics, func(d analysis.Diagnostic) bool {
		return !showFinding(d.Severity, level)
	})
	if r.get("format") == "json" {
		if err := r.addRepairs(ctx, where, roots, merged.Diagnostics, origin); err != nil {
			return fail(err)
		}
	}
	full := jsonReport{Report: merged, Fixed: r.fixed, full: level == "info"}
	if level == "info" {
		full.Matches = selection.Hits
	}
	err = printReport(r.out, r.get("format"), full)
	strict := r.get("fail-on") == "warn"
	return reportExit(err != nil, merged.Errors > 0, warnings, strict, merged.Deferred > 0, *r.flag["require-complete"])
}

// addRepairs attaches the edits that --fix, or --fix --unsafe, would make for
// each finding.
func (r *request) addRepairs(ctx context.Context, where *area, roots []string, ds []analysis.Diagnostic, origin map[string]int) error {
	wanted := map[int]map[string]*analysis.Diagnostic{}
	for i := range ds {
		if d := &ds[i]; fix.Repairable(*d, true) {
			root := origin[d.ID]
			if wanted[root] == nil {
				wanted[root] = map[string]*analysis.Diagnostic{}
			}
			wanted[root][d.ID] = d
		}
	}
	for i, found := range wanted {
		root := roots[i]
		opt, release, err := r.options(ctx, root)
		if err != nil {
			return err
		}
		limit := fix.Limit{Once: true, Keep: func(d analysis.Diagnostic) bool {
			return !strings.HasPrefix(d.Range.File, "../") && found[findingID(where, root, d.ID)] != nil
		}}
		plan, err := fix.Plan(ctx, opt, true, limit, io.Discard)
		release()
		if err != nil {
			return errors.New("Fix analysis unavailable. Check input files.")
		}
		for _, e := range plan.Edits {
			d := found[findingID(where, root, e.ID)]
			if d == nil {
				continue
			}
			if d.Repair == nil {
				d.Repair = &analysis.Repair{Safety: e.Safety}
			}
			at := analysis.Location{File: where.display(filepath.Join(root, filepath.FromSlash(e.File))), Line: e.Range.Line, Column: e.Range.Column, EndLine: e.Range.EndLine, EndColumn: e.Range.EndColumn}
			d.Repair.Edits = append(d.Repair.Edits, analysis.Edit{Range: at, Replacement: e.Replacement})
		}
	}
	return nil
}

func relocate(where *area, root string, d *analysis.Diagnostic) {
	move := func(at *analysis.Location) {
		if at.File != "" && !strings.HasPrefix(at.File, "<") {
			at.File = where.display(filepath.Join(root, filepath.FromSlash(at.File)))
		}
	}
	move(&d.Range)
	d.Related = slices.Clone(d.Related)
	for i := range d.Related {
		move(&d.Related[i])
	}
}

func printChanges(out io.Writer, changes lsp.Changes) error {
	var b strings.Builder
	for _, e := range changes.Edits {
		old, text := strings.Trim(e.Old, "\r\n"), strings.Trim(e.New, "\r\n")
		switch {
		case e.Old == "":
			fmt.Fprintf(&b, "%s add\n%s\n", e.Place, text)
		case e.New == "":
			fmt.Fprintf(&b, "%s delete\n%s\n", e.Place, old)
		case strings.Contains(old+text, "\n"):
			fmt.Fprintf(&b, "%s\n- %s\n+ %s\n", e.Place, strings.ReplaceAll(old, "\n", "\n- "), strings.ReplaceAll(text, "\n", "\n+ "))
		default:
			fmt.Fprintf(&b, "%s %s -> %s\n", e.Place, old, text)
		}
	}
	if changes.From != "" {
		fmt.Fprintf(&b, "%s -> %s\n", changes.From, changes.To)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func printHits(b *strings.Builder, found []lsp.Hit) {
	for _, h := range found {
		at := fmt.Sprintf("%s:%d:%d", h.File, h.Range.Start.Line+1, h.Range.Start.Column+1)
		indent := "  "
		if !h.Declares {
			text := h.Text
			if first, _, more := strings.Cut(text, "\n"); more {
				text = strings.TrimRight(first, "\r") + " ..."
			}
			fmt.Fprintf(b, "%s info %s\n", at, text)
			if h.In != "" {
				fmt.Fprintf(b, "  in: %s\n", h.In)
			}
			indent = "    "
		}
		for _, s := range h.Symbols {
			if h.Declares {
				fmt.Fprintf(b, "%s info %s\n", s.Place, s.Address)
			} else {
				fmt.Fprintf(b, "  %s %s\n", s.Address, s.Place)
			}
			line := func(name, text string) {
				if text != "" {
					fmt.Fprintf(b, "%s%s: %s\n", indent, name, strings.ReplaceAll(text, "\n", "\n"+indent+"  "))
				}
			}
			line("docs", s.Docs)
			line("type", s.Type)
			line("default", s.Default)
			line("value", s.Value)
			line("url", s.URL)
			var refs []string
			for _, r := range s.References {
				refs = append(refs, r.String())
			}
			line("references", strings.Join(refs, "\n"))
		}
	}
}
