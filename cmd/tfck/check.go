package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/fix"
	"github.com/mkusaka/tfck/internal/lsp"
	"github.com/mkusaka/tfck/internal/provider"
)

// check looks at the selected code or changes it.
func check(args []string, out, errOut io.Writer) int {
	fail := func(err error) int { fmt.Fprintln(errOut, err); return 2 }
	r, err := parseRequest(args)
	if err != nil {
		return fail(fmt.Errorf("%w%s\nSee tfck --help", err, correction(err)))
	}
	r.out, r.errOut = out, errOut
	if r.reasons, err = readWaivers(r.suppress); err != nil {
		return fail(errors.New("Invalid suppression file"))
	}
	if r.documents {
		return r.checkDocuments()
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
		where.disk = new(analysis.Disk) // The files have changed.
	}
	if n, err := strconv.Atoi(os.Getenv("TFCK_SLOWEST")); err == nil && n >= 0 {
		where.disk.Costs = new(analysis.Costs)
		defer where.disk.Costs.Print(errOut, n)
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
	opt, release, err := r.options(ctx, locked, r.errOut)
	if err != nil {
		return fail(err)
	}
	defer release()
	found, err := w.Complete(r.selected, dir, r.unfinished, completer(ctx, opt))
	if err != nil {
		return fail(err)
	}
	if r.format == "json" {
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
		changes, err = w.Rewrite(r.selected, r.rewrite)
	case "rename":
		changes, err = w.Rename(r.selected, r.rename)
	case "delete":
		changes, err = w.Delete(r.selected)
	default:
		to := r.move
		if !filepath.IsAbs(to) {
			to = filepath.Join(where.cwd, to)
		}
		changes, err = w.Move(where.places[0].path, filepath.Clean(to))
	}
	if err != nil {
		return fail(err)
	}
	dry := r.dryRun
	if !dry {
		if err := changes.Write(); err != nil {
			return fail(err)
		}
	}
	if r.format == "json" {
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
		opt, release, err := r.options(ctx, root, r.errOut)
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
		callers, unread, done := r.callers(ctx, where, where.disk, root)
		limit.Callers, limit.Unread = callers, unread
		for i := range limit.Callers {
			limit.Callers[i].Disk = nil // Earlier modules may be written already.
		}
		plan, err := fix.Plan(ctx, opt, r.unsafe, limit, r.errOut)
		done()
		release()
		if err != nil {
			return fail(errors.New("Fix analysis unavailable. Check input files."))
		}
		for _, e := range plan.Edits {
			planned[absolute(e.File)] = r.dryRun
			e.File, e.ID = name(e.File), findingID(where, root, e.ID)
			edits = append(edits, e)
		}
		if !r.dryRun {
			err = plan.Write(ctx, root)
		} else if r.format == "text" {
			err = plan.Diff(r.out, name)
		}
		if err != nil {
			return fail(err)
		}
	}
	r.fixed = edits
	if !r.dryRun {
		return 0, false
	}
	if r.format == "json" {
		if err := r.encode(edits); err != nil {
			return fail(errors.New("Cannot print fixes"))
		}
	}
	return min(len(edits), 1), true
}

func overlaps(s lsp.Selection, path string, at analysis.Location) bool {
	return s.Overlaps(path, at.Line, at.Column, at.EndLine, at.EndColumn)
}

func (r *request) report(ctx context.Context, w *lsp.Workspace, where *area) int {
	fail := func(err error) int { fmt.Fprintln(r.errOut, err); return 2 }
	level := r.level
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
	if rev := r.base; rev != "" {
		dir, cleanup, err := baseRoot(ctx, where.top, rev)
		defer cleanup()
		if err != nil {
			return fail(err)
		}
		base = dir
	}
	reports, errs := make([]analysis.Report, len(roots)), make([]error, len(roots))
	before, kept := new(fix.Before), openResults(r.noCache)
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
	if r.rpc() {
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
			disk := where.disk.Watch()
			rules, err := analysis.ReadRules(root)
			wanted := rules["TFCK_UNUSED"]
			findUnused := wanted != "off" && (wanted != "" || level == "info")
			keep := err == nil && !findUnused && base == "" && disk.Costs == nil && r.keepsResults()
			share := func() {
				if len(rules) == 0 && base == "" && !findUnused {
					before.Add(root, reports[i])
				}
			}
			var place keptPlace
			if keep {
				place = kept.place("check", root, []string{root}, r.profile)
				if earlier, found := kept.load(place, disk); found {
					reports[i] = earlier.Report
					kept.seen.Store(root, earlier.Seen)
					share()
					return
				}
			}
			opt, release, err := r.options(ctx, root, r.errOut)
			if err != nil {
				errs[i] = err
				return
			}
			defer release()
			opt.Cases, opt.Disk = true, disk
			if findUnused {
				opt.Unused = unused()
			}
			if rel, err := filepath.Rel(where.top, root); base != "" && err == nil && filepath.IsLocal(rel) {
				opt.Base = filepath.Join(base, rel)
				opt.Source, opt.BaseSource = provider.LockedSourceFacts(ctx, root), provider.LockedSourceFacts(ctx, opt.Base)
			}
			reports[i], errs[i] = analysis.Analyze(ctx, opt)
			if errs[i] == nil && ctx.Err() == nil {
				share()
				if keep {
					seen := disk.Seen()
					kept.seen.Store(root, seen)
					kept.save(place, keptResult{Seen: seen, Report: reports[i]})
				}
			}
			if errs[i] != nil && !errors.Is(errs[i], provider.ErrDuplicateProvider) {
				errs[i] = errors.New("Analysis unavailable. Check input files.")
			} else if errs[i] != nil {
				errs[i] = errors.New("Provider unavailable")
			}
		})
	}
	var between analysis.Report
	var betweenErr error
	if len(roots) > 1 {
		var names []string
		for _, root := range roots {
			if rel, err := filepath.Rel(where.top, root); err == nil {
				names = append(names, filepath.ToSlash(rel))
			}
		}
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					betweenErr = errors.New("internal failure")
				}
			}()
			between, betweenErr = analysis.CheckRepository(ctx, where.top, names, where.disk)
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
		if betweenErr != nil {
			return fail(errors.New("Analysis unavailable. Check input files."))
		}
		roots, reports = append(roots, where.top), append(reports, between) //nolint:makezero // Each root has filled its report by now.
	}
	merged := analysis.Report{Version: "1.0", Diagnostics: []analysis.Diagnostic{}}
	seen, hidden := map[string]bool{}, map[string]bool{}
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
	if r.format == "json" {
		if err := r.addRepairs(ctx, where, merged.Diagnostics, before, kept); err != nil {
			return fail(err)
		}
	}
	full := jsonReport{Report: merged, Fixed: r.fixed, full: level == "info"}
	if level == "info" {
		full.Matches = selection.Hits
	}
	err = printReport(r.out, r.format, full)
	strict := r.failOn == "warn"
	return reportExit(err != nil, merged.Errors > 0, warnings, strict, merged.Deferred > 0, r.requireComplete)
}

// callers prepares the roots that call a module. The options of unread ones
// cannot be determined.
func (r *request) callers(ctx context.Context, where *area, disk *analysis.Disk, module string) (out []analysis.Options, unread []string, release func()) {
	var releases []func()
	for _, root := range where.roots([]string{module}) {
		if root == module {
			continue
		}
		opt, done, err := r.options(ctx, root, io.Discard)
		if err != nil {
			unread = append(unread, root)
			continue
		}
		opt.Disk = disk
		out, releases = append(out, opt), append(releases, done)
	}
	return out, unread, func() {
		for _, done := range releases {
			done()
		}
	}
}

// findingPlace identifies a finding in every analysis that reports it.
type findingPlace struct {
	path, code   string
	line, column int
}

// addRepairs attaches the edits that --fix, or --fix --unsafe, would make for
// each finding. Like --fix it looks at the module that contains the finding, not
// at the root that led there, and only at the selected places.
func (r *request) addRepairs(ctx context.Context, where *area, ds []analysis.Diagnostic, before *fix.Before, kept *results) error {
	wanted := map[string]map[findingPlace]*analysis.Diagnostic{}
	for i := range ds {
		d := &ds[i]
		path := d.Range.File
		if !filepath.IsAbs(path) {
			path = filepath.Join(where.cwd, filepath.FromSlash(path))
		}
		if dir := filepath.Dir(path); fix.Repairable(*d, true) && where.covers(path) && where.dirs[dir] != nil {
			if wanted[dir] == nil {
				wanted[dir] = map[findingPlace]*analysis.Diagnostic{}
			}
			wanted[dir][findingPlace{path, d.Code, d.Range.Line, d.Range.Column}] = d
		}
	}
	// Each module has findings of its own, so the plans do not share any.
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, min(4, runtime.GOMAXPROCS(0))))
	for dir, found := range wanted {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() {
				_ = recover() // The findings stand without a repair.
				<-slots
			}()
			r.planRepairs(ctx, where, dir, found, before, kept)
		})
	}
	wg.Wait()
	return ctx.Err()
}

func (r *request) planRepairs(ctx context.Context, where *area, dir string, found map[findingPlace]*analysis.Diagnostic, before *fix.Before, kept *results) {
	disk, roots := where.disk.Watch(), where.roots([]string{dir})
	places := slices.SortedFunc(maps.Keys(found), func(a, b findingPlace) int {
		return cmp.Or(cmp.Compare(a.path, b.path), cmp.Compare(a.line, b.line), cmp.Compare(a.column, b.column), cmp.Compare(a.code, b.code))
	})
	var place keptPlace
	if r.keepsResults() && disk.Costs == nil {
		place = kept.place("repair", dir, append([]string{dir}, roots...), r.profile, where.cwd, fmt.Sprint(places))
		if earlier, ok := kept.load(place, disk); ok && len(earlier.Repairs) == len(places) {
			for i, p := range places {
				found[p].Repair, found[p].NoRepair = earlier.Repairs[i].Repair, earlier.Repairs[i].Skipped
			}
			return
		}
	}
	opt, release, err := r.options(ctx, dir, io.Discard)
	if err != nil {
		return
	}
	defer release()
	opt.Disk = disk
	byID := map[string]*analysis.Diagnostic{}
	name := func(file string) string { return where.display(filepath.Join(dir, filepath.FromSlash(file))) }
	limit := fix.Limit{Name: name, Once: true, Before: before, Keep: func(d analysis.Diagnostic) bool {
		same := found[findingPlace{filepath.Join(dir, filepath.FromSlash(d.Range.File)), d.Code, d.Range.Line, d.Range.Column}]
		if same != nil {
			byID[d.ID] = same
		}
		return same != nil
	}}
	callers, unread, done := r.callers(ctx, where, disk, dir)
	defer done()
	limit.Callers, limit.Unread = callers, unread
	plan, err := fix.Plan(ctx, opt, true, limit, io.Discard)
	if err != nil {
		return // A variable file of the root cannot be read here, for example.
	}
	for id, reason := range plan.Skipped {
		if d := byID[id]; d != nil {
			d.NoRepair = reason
		}
	}
	for _, e := range plan.Edits {
		d := byID[e.ID]
		if d == nil {
			continue
		}
		if d.Repair == nil {
			d.Repair, d.NoRepair = &analysis.Repair{Safety: e.Safety}, ""
		}
		at := analysis.Location{File: d.Range.File, Line: e.Range.Line, Column: e.Range.Column, EndLine: e.Range.EndLine, EndColumn: e.Range.EndColumn}
		d.Repair.Edits = append(d.Repair.Edits, analysis.Edit{Range: at, Replacement: e.Replacement})
	}
	seen := disk.Seen()
	for _, root := range roots {
		if root == dir {
			continue
		}
		// The report of a caller was ready, and depends on what was seen for it.
		earlier, ok := kept.seen.Load(root)
		if !ok {
			return
		}
		maps.Copy(seen, earlier.(analysis.Seen))
	}
	if ctx.Err() == nil {
		result := keptResult{Seen: seen}
		for _, p := range places {
			result.Repairs = append(result.Repairs, keptRepair{found[p].Repair, found[p].NoRepair})
		}
		kept.save(place, result)
	}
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
