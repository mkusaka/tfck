package fix

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/rule"
)

type Edit struct {
	File  string `json:"file"`
	Range struct {
		Line      int `json:"line"`
		Column    int `json:"column"`
		EndLine   int `json:"end_line"`
		EndColumn int `json:"end_column"`
	} `json:"range"`
	Replacement string `json:"replacement"`
	ID          string `json:"diagnostic_id"`
	Code        string `json:"code"`
	Safety      string `json:"safety"`
}

type finding struct {
	diagnostic analysis.Diagnostic
	site       Span
	changes    []change // one logical repair may need several indivisible splices
}

type repair struct {
	file, safety string
	source       []byte // snapshot addressed by changes
	changes      []change
	findings     []finding
}

type Result struct {
	Edits    []Edit
	Skipped  map[string]string // Why a repair was refused, by the ID of the finding.
	original map[string][]byte
	changes  map[string][]change
}

const maxRounds = 3

// Limit restricts a plan. The zero value repairs everything below the root.
type Limit struct {
	Keep func(analysis.Diagnostic) bool
	Name func(string) string // How to display a file.
	// Once stops after one round, for a Keep that depends on positions.
	Once bool
	// Callers are roots that call the module. A repair must not break them.
	Callers []analysis.Options
	// Unread are such roots whose options cannot be determined.
	Unread []string
	// Before optionally shares what the callers report without any repair
	// between plans, as long as no file changes.
	Before *Before
}

// Before holds the analysis of each root as it is. The zero value is ready.
type Before struct{ reports sync.Map }

// Add takes the report of a root that was analyzed with its cases, and without
// rules or a base revision.
func (b *Before) Add(root string, report analysis.Report) {
	b.reports.Store(root, func() (analysis.Report, error) { return report, nil })
}

func (b *Before) analyze(ctx context.Context, opt analysis.Options) (analysis.Report, error) {
	if b == nil {
		return analysis.Analyze(ctx, opt)
	}
	once, _ := b.reports.LoadOrStore(opt.Root, sync.OnceValues(func() (analysis.Report, error) { return analysis.Analyze(ctx, opt) }))
	return once.(func() (analysis.Report, error))()
}

// Plan only returns edits in the original snapshot, never in intermediate overlays.
func Plan(ctx context.Context, opt analysis.Options, unsafe bool, limit Limit, stderr io.Writer) (Result, error) {
	opt.FixSources = true
	// Verify edits against the original severities, but do not repair a rule that is off.
	rules := opt.Rules
	skip := func(d analysis.Diagnostic) bool {
		return rules[d.Code] == "off" || limit.Keep != nil && !limit.Keep(d) || linked(opt.Root, d.Range.File)
	}
	opt.Rules = nil
	if opt.Disk == nil {
		opt.Disk = new(analysis.Disk)
	}
	if opt.Cache == nil {
		opt.Cache = new(analysis.SyntaxCache)
	}
	baseline, err := analysis.Analyze(ctx, opt)
	result := Result{Edits: []Edit{}, original: maps.Clone(baseline.Sources), changes: map[string][]change{}, Skipped: map[string]string{}}
	if err != nil {
		return result, err
	}
	// Explicit inputs may use arbitrary extensions, even .tf. They must not
	// become edit targets, nor shadow a config snapshot via a shared basename.
	inputs := map[string]bool{}
	for _, path := range opt.Vars {
		inputs[filepath.Base(path)] = true
		if !filepath.IsAbs(path) {
			path = filepath.Join(opt.Root, path)
		}
		root, _ := filepath.Abs(opt.Root)
		abs, _ := filepath.Abs(path)
		if rel, err := filepath.Rel(root, abs); err == nil {
			inputs[filepath.ToSlash(rel)] = true
		}
	}
	opt.Files = maps.Clone(opt.Files)
	if opt.Files == nil {
		opt.Files = map[string][]byte{}
	}
	for name, b := range baseline.Sources {
		if configPath(configTail(name)) && !inputs[name] {
			opt.Files[filepath.FromSlash(name)] = b
		}
	}
	module := opt // As it is now, before any repair.
	var accepted []repair
	notes := &skipNotes{stderr: stderr, applied: result.changes, name: limit.Name, reasons: result.Skipped}
	rounds := maxRounds
	if limit.Once {
		rounds = 1
	}
	for range rounds {
		candidates, err := collect(ctx, baseline, unsafe, inputs, skip, notes)
		if err != nil {
			return result, err
		}
		candidates = withoutConflicts(candidates, notes)
		matches := map[string]bool{}
		ready := candidates[:0]
		for _, r := range candidates {
			if _, ok := matches[r.file]; !ok {
				src, known := result.original[r.file]
				matches[r.file] = !known || bytes.Equal(r.source, apply(src, result.changes[r.file]))
			}
			if _, ok := rebaseChanges(r.changes, result.changes[r.file]); !ok || !matches[r.file] {
				notes.add(r, "overlaps an earlier edit or source changed")
				continue
			}
			ready = append(ready, r)
		}
		if len(ready) == 0 {
			break
		}
		kept, after, overlays, err := verify(ctx, opt, baseline, ready, notes, func(v verification) ([]*repair, error) {
			return revealedRepairs(ctx, v, inputs, skip, result.changes, ready)
		})
		if err != nil {
			return result, err
		}
		if len(kept) == 0 {
			break
		}
		// All accepted spans address the snapshot at the start of this round.
		start := len(accepted)
		for _, r := range kept {
			if _, known := result.original[r.file]; !known {
				result.original[r.file] = r.source
			}
			changes, _ := rebaseChanges(r.changes, result.changes[r.file])
			accepted = append(accepted, repair{file: r.file, safety: r.safety, changes: changes, findings: r.findings})
		}
		for _, r := range accepted[start:] {
			result.changes[r.file] = append(result.changes[r.file], r.changes...)
		}
		for _, edits := range result.changes {
			sortChanges(edits)
		}
		opt.Files, baseline = overlays, after
	}
	accepted, err = keepsCallers(ctx, module, limit, accepted, result.original, notes)
	if err != nil {
		return result, err
	}
	clear(result.changes)
	for _, r := range accepted {
		result.changes[r.file] = append(result.changes[r.file], r.changes...)
	}
	for _, edits := range result.changes {
		sortChanges(edits)
	}
	indexes := map[string]lineIndex{}
	for _, r := range accepted {
		index, ok := indexes[r.file]
		if !ok {
			index = positions(result.original[r.file])
			indexes[r.file] = index
		}
		for _, c := range r.changes {
			d := r.findings[0].diagnostic
			e := Edit{File: r.file, Replacement: c.text, ID: d.ID, Code: d.Code, Safety: r.safety}
			e.Range.Line, e.Range.Column = index.position(c.Start)
			e.Range.EndLine, e.Range.EndColumn = index.position(c.End)
			result.Edits = append(result.Edits, e)
		}
	}
	slices.SortStableFunc(result.Edits, func(a, b Edit) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Range.Line, b.Range.Line), cmp.Compare(a.Range.Column, b.Range.Column))
	})
	return result, ctx.Err()
}

// linked reports whether a file is a symbolic link. Others can depend on its
// target, so it is not edited.
func linked(root, name string) bool {
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name)))
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func collect(ctx context.Context, report analysis.Report, unsafe bool, inputs map[string]bool, skip func(analysis.Diagnostic) bool, notes *skipNotes) ([]*repair, error) {
	byFile := map[string][]analysis.Diagnostic{}
	for _, d := range report.Diagnostics {
		file := d.Range.File
		tail := configTail(file)
		if (file == tail || notes != nil) && configPath(tail) && strings.HasSuffix(file, ".tf") && !inputs[file] && Repairable(d, unsafe) && !skip(d) {
			byFile[file] = append(byFile[file], d)
		}
	}
	if len(byFile) == 0 {
		return nil, nil
	}
	var repairs []*repair
	for _, name := range slices.Sorted(maps.Keys(byFile)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		outside := strings.HasPrefix(name, "../")
		if !report.LocalDirs[filepath.Dir(filepath.FromSlash(name))] {
			continue
		}
		src := parse(name, string(report.Sources[name]))
		index := positions(report.Sources[name])
		var names []NameRequest
		var safe, risky []finding
		for _, d := range byFile[name] {
			s, ok := index.span(d.Range)
			if !ok || s.Start >= s.End {
				continue
			}
			f := finding{diagnostic: d, site: s}
			if safeName(d) || assumedName(d) {
				safe = append(safe, f)
				names = append(names, NameRequest{s, d.Code, d.Suggestion})
			} else {
				risky = append(risky, f)
			}
		}
		for i, c := range src.names(ctx, names) {
			if c.Start < c.End {
				safe[i].changes = []change{c}
			}
		}
		src.unsafe(ctx, risky)
		starts := map[int][]*repair{}
		for _, f := range append(safe, risky...) {
			if len(f.changes) == 0 {
				continue
			}
			sortChanges(f.changes)
			at := f.changes[0].Start
			if i := slices.IndexFunc(starts[at], func(r *repair) bool { return slices.Equal(r.changes, f.changes) }); i >= 0 {
				r := starts[at][i]
				r.findings = append(r.findings, f)
				continue
			}
			safety := "safe"
			if !safeName(f.diagnostic) {
				safety = "unsafe"
			}
			r := &repair{name, safety, report.Sources[name], f.changes, []finding{f}}
			if outside {
				notes.add(r, "outside the selected places; add "+strconv.Quote(path.Dir(notes.display(name))))
			} else {
				repairs = append(repairs, r)
			}
			starts[at] = append(starts[at], r)
		}
	}
	return repairs, nil
}

// Repairable reports whether a repair of a finding may exist. Only Plan can
// tell whether it holds.
func Repairable(d analysis.Diagnostic, unsafe bool) bool {
	if strings.HasSuffix(d.Range.File, ".json") {
		return false // Edits need native syntax.
	}
	return safeName(d) || unsafe && (unsafeCode(d.Code) || assumedName(d))
}

// assumedName accepts what would be a safe repair if a lockfile selected the
// version of the provider that it rests on.
func assumedName(d analysis.Diagnostic) bool {
	if d.Severity != "warning" {
		return false
	}
	d.Severity = "error"
	return safeName(d)
}

func safeName(d analysis.Diagnostic) bool {
	r, _ := rule.Lookup(d.Code)
	if r.Fix != "safe" || d.Suggestion == "" || d.AmbiguousSuggestion {
		return false
	}
	return r.Level == "warning" || d.Severity == "error"
}

type skippedEdit struct {
	file, code string
	change
}

type skipNotes struct {
	stderr  io.Writer
	applied map[string][]change
	seen    map[skippedEdit]bool
	reasons map[string]string
	name    func(string) string
}

func (n *skipNotes) display(file string) string {
	if n == nil || n.name == nil {
		return file
	}
	return n.name(file)
}

func (n *skipNotes) add(r *repair, reason string) {
	if n == nil {
		return
	}
	d := r.findings[0].diagnostic
	c := r.changes[0]
	if s, ok := project(c.Span, n.applied[r.file]); ok {
		c.Span = s
	}
	key := skippedEdit{r.file, d.Code, c}
	if n.seen[key] {
		return
	}
	if n.seen == nil {
		n.seen = map[skippedEdit]bool{}
	}
	n.seen[key] = true
	if n.reasons != nil {
		n.reasons[d.ID] = reason
	}
	fmt.Fprintf(n.stderr, "%s:%d:%d [%s] skipped fix: %s\n", n.display(d.Range.File), d.Range.Line, d.Range.Column, d.Code, reason)
}

func withoutConflicts(candidates []*repair, notes *skipNotes) []*repair {
	slices.SortStableFunc(candidates, func(a, b *repair) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.changes[0].Start, b.changes[0].Start))
	})
	conflict := make([]bool, len(candidates))
	for i, a := range candidates {
		for j := i + 1; j < len(candidates); j++ {
			b := candidates[j]
			if a.file != b.file || b.changes[0].Start > a.changes[len(a.changes)-1].End {
				break
			}
			if changesConflict(a.changes, b.changes) {
				conflict[i], conflict[j] = true, true
			}
		}
	}
	var keep []*repair
	for i, r := range candidates {
		if conflict[i] {
			notes.add(r, "overlapping edits")
		} else {
			keep = append(keep, r)
		}
	}
	return keep
}

func sortChanges(edits []change) {
	slices.SortStableFunc(edits, func(a, b change) int { return cmp.Compare(a.Start, b.Start) })
}

func apply(src []byte, edits []change) []byte {
	if len(edits) == 0 {
		return src
	}
	out := make([]byte, 0, len(src))
	last := 0
	for _, e := range edits {
		out = keepGap(out, src, last, e.Start)
		out = append(out, e.text...)
		last = e.End
	}
	return keepGap(out, src, last, len(src))
}

func rebaseChanges(changes, prior []change) ([]change, bool) {
	if len(prior) == 0 {
		return changes, true
	}
	rebased := slices.Clone(changes)
	for i := range rebased {
		s, ok := projectGap(rebased[i].Span, prior)
		if !ok {
			return nil, false
		}
		rebased[i].Span = s
	}
	return rebased, true
}

// project maps a span from the patched snapshot back into its predecessor.
// Replacements have no byte-by-byte correspondence across snapshots, but the
// span may contain whole ones. See projectGap for a span without any.
func project(s Span, edits []change) (Span, bool) {
	var delta, a, b int
	for _, e := range edits {
		start := e.Start + delta
		end := start + len(e.text)
		if s.Start > start && s.Start < end || s.End > start && s.End < end {
			return Span{}, false
		}
		step := end - start - (e.End - e.Start)
		delta += step
		if s.Start >= end {
			a = delta
		}
		if s.End > start && s.End >= end {
			b = delta
		}
	}
	if s.Start == s.End {
		b = a
	}
	return Span{s.Start - a, s.End - b}, true
}
