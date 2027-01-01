package fix

import (
	"context"
	"maps"
	"path/filepath"

	"github.com/mkusaka/tfck/internal/analysis"
)

// keepsCallers drops repairs that cause an error in a root that calls the
// module. All changes address the original files.
func keepsCallers(ctx context.Context, root string, callers []analysis.Options, accepted []repair, original map[string][]byte, notes *skipNotes) ([]repair, error) {
	if len(accepted) == 0 {
		return accepted, nil
	}
	for _, opt := range callers {
		opt.FixSources, opt.Rules, opt.Cases = true, nil, false
		if opt.Cache == nil {
			opt.Cache = new(analysis.SyntaxCache)
		}
		before, err := analysis.Analyze(ctx, opt)
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			continue // A root that cannot be read says nothing about the repair.
		}
		fine := func(repairs []repair) bool {
			patched := opt
			patched.Files = maps.Clone(opt.Files)
			if patched.Files == nil {
				patched.Files = map[string][]byte{}
			}
			changes := map[string][]change{}
			for _, r := range repairs {
				changes[r.file] = append(changes[r.file], r.changes...)
			}
			for file, edits := range changes {
				sortChanges(edits)
				name, err := filepath.Rel(opt.Root, filepath.Join(root, filepath.FromSlash(file)))
				if err != nil {
					return false
				}
				patched.Files[filepath.ToSlash(name)] = apply(original[file], edits)
			}
			after, err := analysis.Analyze(ctx, patched)
			return err == nil && !addsError(before, after)
		}
		if fine(accepted) {
			continue
		}
		// A later repair can depend on an earlier one, so try them in order.
		const maxTrials = 32
		kept := accepted[:0:0]
		for i, r := range accepted {
			if i < maxTrials && fine(append(kept[:len(kept):len(kept)], r)) {
				kept = append(kept, r)
			} else {
				notes.add(&r, "it causes an error in "+notes.display(filepath.ToSlash(relativeRoot(root, opt.Root)))+", which calls this module")
			}
		}
		accepted = kept
	}
	return accepted, ctx.Err()
}

func relativeRoot(from, to string) string {
	if rel, err := filepath.Rel(from, to); err == nil {
		return rel
	}
	return to
}

// addsError compares by text, since edits move positions.
func addsError(before, after analysis.Report) bool {
	type issue struct{ code, message, file string }
	count := map[issue]int{}
	for _, d := range before.Diagnostics {
		if d.Severity == "error" {
			count[issue{d.Code, d.Message, d.Range.File}]++
		}
	}
	for _, d := range after.Diagnostics {
		if d.Severity == "error" {
			k := issue{d.Code, d.Message, d.Range.File}
			if count[k]--; count[k] < 0 {
				return true
			}
		}
	}
	return false
}
