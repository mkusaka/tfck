package fix

import (
	"cmp"
	"context"
	"io"
	"maps"
	"path/filepath"
	"slices"

	"github.com/mkusaka/tfck/internal/analysis"
)

type verification struct {
	report               analysis.Report
	files                map[string][]byte
	newErrors, remaining int
}

func (v verification) score() int { return v.newErrors + v.remaining }

func (v verification) reason() string {
	if v.newErrors != 0 {
		return "verification found a new error or duplicate key"
	}
	return "verification still found the diagnostic"
}

func verify(ctx context.Context, opt analysis.Options, before analysis.Report, batch []*repair, stderr io.Writer) ([]*repair, analysis.Report, map[string][]byte, error) {
	const maxTrials = 32
	trials := 0
	check := func(rs []*repair) (verification, error) {
		if len(rs) == 0 {
			return verification{report: before, files: opt.Files}, nil
		}
		trials++
		return verifyBatch(ctx, opt, before, rs)
	}
	v, err := check(batch)
	if err != nil || v.score() == 0 {
		return batch, v.report, v.files, err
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
				note(stderr, batch[i], v.reason())
				batch, v, improved = trial, after, true
				break
			}
		}
		if !improved {
			break
		}
	}
	if v.score() == 0 {
		return batch, v.report, v.files, nil
	}
	// Multiple edits can fail together without any single omission helping.
	// Try verified subsets rather than writing or discarding the whole batch.
	kept := []*repair{}
	best, _ := check(kept)
	var salvage func([]*repair) error
	salvage = func(rs []*repair) error {
		if trials >= maxTrials {
			for _, r := range rs {
				note(stderr, r, "verification limit reached")
			}
			return nil
		}
		trial := append(slices.Clone(kept), rs...)
		after, err := check(trial)
		if err != nil {
			return err
		}
		if after.score() == 0 {
			kept, best = trial, after
		} else if len(rs) == 1 {
			note(stderr, rs[0], after.reason())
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
	for _, r := range batch {
		changes[r.file] = append(changes[r.file], r.changes...)
	}
	opt.Files = maps.Clone(opt.Files)
	for file, edits := range changes {
		sortChanges(edits)
		opt.Files[filepath.FromSlash(file)] = apply(before.Sources[file], edits)
	}
	after, err := analysis.Analyze(ctx, opt)
	v := verification{report: after, files: opt.Files}
	if err != nil {
		return v, err
	}
	beforePos, afterPos := map[string]lineIndex{}, map[string]lineIndex{}
	index := func(m map[string]lineIndex, report analysis.Report, file string) lineIndex {
		if p, ok := m[file]; ok {
			return p
		}
		p := positions(report.Sources[file])
		m[file] = p
		return p
	}
	back := func(r analysis.Location) (analysis.Location, bool) {
		edits := changes[r.File]
		if len(edits) == 0 {
			return r, true
		}
		s, ok := index(afterPos, after, r.File).span(r)
		if !ok {
			return r, false
		}
		s, ok = project(s, edits, false)
		p := index(beforePos, before, r.File)
		r.Line, r.Column = p.position(s.Start)
		r.EndLine, r.EndColumn = p.position(s.End)
		return r, ok
	}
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
	prior := map[issue][][]analysis.Location{}
	for _, d := range before.Diagnostics {
		if blocking(d) {
			k := key(d)
			prior[k] = append(prior[k], d.Related)
		}
	}
	for _, d := range after.Diagnostics {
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
				v.newErrors++
			} else {
				prior[k] = slices.Delete(prior[k], i, i+1)
			}
		}
	}
	return v, nil
}
