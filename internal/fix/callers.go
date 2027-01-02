package fix

import (
	"context"
	"errors"
	"maps"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/mkusaka/tfck/internal/analysis"
)

var errUnavailable = errors.New("analysis unavailable")

// keepsCallers drops repairs that cause an error in a root that calls the
// module, also one that only some inputs of the root lead to. All changes
// address the original files.
func keepsCallers(ctx context.Context, root string, callers []analysis.Options, unread []string, accepted []repair, original map[string][]byte, notes *skipNotes) ([]repair, error) {
	if len(accepted) == 0 {
		return accepted, nil
	}
	cache := new(analysis.SyntaxCache)
	// trial analyzes one caller and returns how to check repairs in it.
	trial := func(opt analysis.Options) (func([]repair) bool, error) {
		opt.FixSources, opt.Rules, opt.Cases = true, nil, true
		if opt.Cache == nil {
			opt.Cache = cache
		}
		before, err := analysis.Analyze(ctx, opt)
		if err != nil {
			return nil, err
		}
		own, err := filepath.Rel(opt.Root, root)
		if err != nil {
			return nil, err
		}
		own = filepath.ToSlash(own)
		return func(repairs []repair) bool {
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
			return err == nil && !addsError(before, after, own)
		}, nil
	}
	// Most callers accept all repairs at once, so ask them side by side.
	type answer struct {
		fine func([]repair) bool
		all  bool
		err  error
	}
	answers := make([]answer, len(callers))
	slots := make(chan struct{}, min(4, runtime.GOMAXPROCS(0)))
	var wg sync.WaitGroup
	for i, opt := range callers {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					answers[i].err = errUnavailable
				}
				<-slots
			}()
			a := &answers[i]
			if a.fine, a.err = trial(opt); a.err == nil {
				a.all = a.fine(accepted)
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, opt := range callers {
		fine := answers[i].fine
		if answers[i].err != nil {
			unread = append(unread, opt.Root)
			continue
		}
		if answers[i].all {
			continue
		}
		// A later repair can depend on an earlier one, so try them in order.
		const maxTrials = 32
		kept := accepted[:0:0]
		for i, r := range accepted {
			if i < maxTrials && fine(append(slices.Clip(kept), r)) {
				kept = append(kept, r)
			} else {
				notes.add(&r, "it causes an error in "+notes.display(filepath.ToSlash(relativeRoot(root, opt.Root)))+", which calls this module")
			}
		}
		accepted = kept
	}
	if len(unread) > 0 {
		for i := range accepted {
			notes.add(&accepted[i], "it cannot be checked in "+notes.display(filepath.ToSlash(relativeRoot(root, unread[0])))+", which calls this module")
		}
		return nil, ctx.Err()
	}
	return accepted, ctx.Err()
}

func relativeRoot(from, to string) string {
	if rel, err := filepath.Rel(from, to); err == nil {
		return rel
	}
	return to
}

// addsError compares by text, since edits move positions. What only some inputs
// lead to is a warning. In the module itself a repair may have revealed it, such
// as by correcting the name of an input, so it counts outside of it only.
func addsError(before, after analysis.Report, own string) bool {
	type issue struct{ code, message, file string }
	key := func(d analysis.Diagnostic) (issue, bool) {
		message, _, conditional := strings.Cut(d.Message, ", when ")
		return issue{d.Code, message, d.Range.File}, d.Severity == "error" || conditional && path.Dir(d.Range.File) != own
	}
	count := map[issue]int{}
	for _, d := range before.Diagnostics {
		if k, ok := key(d); ok {
			count[k]++
		}
	}
	for _, d := range after.Diagnostics {
		if k, ok := key(d); ok {
			if count[k]--; count[k] < 0 {
				return true
			}
		}
	}
	return false
}
