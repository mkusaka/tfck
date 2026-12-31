package fix

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/mkusaka/tfck/internal/analysis"
)

type verification struct {
	report    analysis.Report
	files     map[string][]byte
	newErrors []analysis.Diagnostic
	remaining int
	kept      []*repair

	sources map[string][]byte
	changes map[string][]change
	back    func(analysis.Location) (analysis.Location, bool)
}

func (v verification) score() int { return len(v.newErrors) + v.remaining }

func (v verification) reason(without verification) string {
	for _, d := range v.newErrors {
		// When rejecting one edit from a batch, omit errors that the other
		// edits still reveal. Compare positions in the common input snapshot.
		loc, ok := v.back(d.Range)
		if slices.ContainsFunc(without.newErrors, func(other analysis.Diagnostic) bool {
			if d.Code != other.Code || d.Address != other.Address || d.Message != other.Message {
				return false
			}
			otherLoc, valid := without.back(other.Range)
			return ok && valid && loc == otherLoc
		}) {
			continue
		}
		return fmt.Sprintf("verification found a new error or duplicate key at %s:%d:%d [%s]", d.Range.File, d.Range.Line, d.Range.Column, d.Code)
	}
	return "verification still found the diagnostic"
}

func verify(ctx context.Context, opt analysis.Options, before analysis.Report, batch []*repair, notes *skipNotes, follow func(verification) ([]*repair, error)) ([]*repair, analysis.Report, map[string][]byte, error) {
	const maxTrials = 32
	trials := 0
	check := func(rs []*repair) (verification, error) {
		if len(rs) == 0 {
			return verification{report: before, files: opt.Files}, nil
		}
		for round := 1; ; round++ {
			trials++
			v, err := verifyBatch(ctx, opt, before, rs)
			if err != nil || v.score() == 0 {
				v.kept = rs
				return v, err
			}
			if v.remaining != 0 || follow == nil || round == maxRounds || trials == maxTrials {
				return v, nil
			}
			more, err := follow(v)
			if err != nil || len(more) == 0 {
				return v, err
			}
			// Verify the entire chain against the pre-trial report, not just
			// the most recent overlay. No intermediate state is accepted.
			rs = append(slices.Clone(rs), more...)
		}
	}
	v, err := check(batch)
	if err != nil || v.score() == 0 {
		return v.kept, v.report, v.files, err
	}
	size := func(r *repair) int {
		n := 0
		for _, c := range r.changes {
			n += max(c.End-c.Start, len(c.text))
		}
		return n
	}
	batch = slices.Clone(batch)
	slices.SortStableFunc(batch, func(a, b *repair) int { return cmp.Compare(size(a), size(b)) })
	// Prefer removing the smallest splice that improves verification. A fix
	// can fail elsewhere in the module, so a nearby diagnostic is not proof
	// that an edit caused it.
	for len(batch) > 0 && v.score() != 0 {
		improved := false
		for i := range batch {
			if trials >= maxTrials/2 {
				break
			}
			trial := slices.Delete(slices.Clone(batch), i, i+1)
			after, err := check(trial)
			if err != nil {
				return nil, analysis.Report{}, nil, err
			}
			if after.score() < v.score() {
				notes.add(batch[i], v.reason(after))
				batch, v, improved = trial, after, true
				break
			}
		}
		if !improved {
			break
		}
	}
	if v.score() == 0 {
		return v.kept, v.report, v.files, nil
	}
	// Multiple edits can fail together without any single omission helping.
	// Try verified subsets rather than writing or discarding the whole batch.
	kept := []*repair{}
	best, _ := check(kept)
	var salvage func([]*repair) error
	salvage = func(rs []*repair) error {
		if trials >= maxTrials {
			for _, r := range rs {
				notes.add(r, "verification limit reached")
			}
			return nil
		}
		trial := append(slices.Clone(kept), rs...)
		after, err := check(trial)
		if err != nil {
			return err
		}
		if after.score() == 0 {
			kept, best = after.kept, after
		} else if len(rs) == 1 {
			notes.add(rs[0], after.reason(best))
		} else {
			mid := len(rs) / 2
			if err := salvage(rs[mid:]); err != nil {
				return err
			}
			return salvage(rs[:mid])
		}
		return nil
	}
	if err := salvage(batch); err != nil {
		return nil, analysis.Report{}, nil, err
	}
	return kept, best.report, best.files, nil
}

func verifyBatch(ctx context.Context, opt analysis.Options, before analysis.Report, batch []*repair) (verification, error) {
	changes := map[string][]change{}
	sources := before.Sources
	copied := false
	for _, r := range batch {
		changes[r.file] = append(changes[r.file], r.changes...)
		if _, ok := sources[r.file]; !ok {
			// A dependent repair can be in a newly loaded local module.
			if !copied {
				sources = maps.Clone(sources)
				copied = true
			}
			sources[r.file] = r.source
		}
	}
	opt.Files = maps.Clone(opt.Files)
	for file, edits := range changes {
		sortChanges(edits)
		opt.Files[filepath.FromSlash(file)] = apply(sources[file], edits)
	}
	after, err := analysis.Analyze(ctx, opt)
	v := verification{report: after, files: opt.Files, sources: sources, changes: changes}
	if err != nil {
		return v, err
	}
	beforePos, afterPos := map[string]lineIndex{}, map[string]lineIndex{}
	index := func(m map[string]lineIndex, src map[string][]byte, file string) lineIndex {
		if p, ok := m[file]; ok {
			return p
		}
		p := positions(src[file])
		m[file] = p
		return p
	}
	back := func(r analysis.Location) (analysis.Location, bool) {
		edits := changes[r.File]
		if len(edits) == 0 {
			return r, true
		}
		s, ok := index(afterPos, after.Sources, r.File).span(r)
		if !ok {
			return r, false
		}
		s, ok = project(s, edits, false)
		p := index(beforePos, sources, r.File)
		r.Line, r.Column = p.position(s.Start)
		r.EndLine, r.EndColumn = p.position(s.End)
		return r, ok
	}
	v.back = back
	type site struct {
		code, address string
		loc           analysis.Location
	}
	ignored := map[site]int{}
	for _, r := range batch {
		for _, f := range r.findings {
			d := f.diagnostic
			ignored[site{d.Code, d.Address, d.Range}]++
		}
	}
	type issue struct {
		site
		severity, certainty, message, provider string
	}
	key := func(d analysis.Diagnostic) issue {
		return issue{site{d.Code, d.Address, d.Range}, d.Severity, d.Certainty, d.Message, d.Provider}
	}
	blocking := func(d analysis.Diagnostic) bool { return d.Severity == "error" || d.Code == "TFCK_DUPLICATE_KEY" }
	all := func(r analysis.Report) []analysis.Diagnostic {
		if len(r.InSource) != 0 {
			return slices.Concat(r.Diagnostics, r.InSource)
		}
		return r.Diagnostics
	}
	// A waiver is not evidence that an edit repaired or did not introduce an error.
	prior := map[issue][][]analysis.Location{}
	for _, d := range all(before) {
		if blocking(d) {
			k := key(d)
			prior[k] = append(prior[k], d.Related)
		}
	}
	for _, d := range all(after) {
		revealed := d // Keep the location in the attempted patched text for stderr.
		var ok bool
		d.Range, ok = back(d.Range)
		if ok {
			s := site{d.Code, d.Address, d.Range}
			if ignored[s] != 0 {
				v.remaining++
				delete(ignored, s)
			}
		}
		if blocking(d) {
			k := key(d)
			var related []analysis.Location
			for _, loc := range d.Related {
				old, mapped := back(loc)
				ok = ok && mapped
				related = append(related, old)
			}
			i := slices.IndexFunc(prior[k], func(p []analysis.Location) bool { return slices.Equal(p, related) })
			if !ok || i < 0 {
				v.newErrors = append(v.newErrors, revealed)
			} else {
				prior[k] = slices.Delete(prior[k], i, i+1)
			}
		}
	}
	return v, nil
}

func revealedRepairs(ctx context.Context, v verification, inputs map[string]bool, skip func(analysis.Diagnostic) bool, previous map[string][]change, initial []*repair) ([]*repair, error) {
	for _, d := range v.newErrors {
		if !safeName(d) || slices.ContainsFunc(v.report.InSource, func(ignored analysis.Diagnostic) bool { return ignored.ID == d.ID }) {
			return nil, nil
		}
	}
	report := v.report
	report.Diagnostics = v.newErrors
	more, err := collect(ctx, report, false, inputs, skip, nil)
	if err != nil {
		return nil, err
	}
	covered := map[string]bool{}
	for _, r := range more {
		changes, ok := rebaseChanges(r.changes, v.changes[r.file])
		if !ok {
			return nil, nil
		}
		if _, ok := rebaseChanges(changes, previous[r.file]); !ok {
			return nil, nil
		}
		r.changes = changes
		if src, ok := v.sources[r.file]; ok {
			r.source = src
		}
		for i := range r.findings {
			d := &r.findings[i].diagnostic
			loc, ok := v.back(d.Range)
			if !ok {
				return nil, nil
			}
			d.Range = loc
			covered[d.ID] = true
		}
	}
	// Do not let a trial create a conflict with an edit another subset may keep.
	combined := append(slices.Clone(initial), more...)
	if len(covered) != len(v.newErrors) || len(withoutConflicts(combined, nil)) != len(combined) {
		return nil, nil
	}
	return more, nil
}
