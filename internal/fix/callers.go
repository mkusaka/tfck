package fix

import (
	"context"
	"encoding/json"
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
func keepsCallers(ctx context.Context, module analysis.Options, limit Limit, accepted []repair, original map[string][]byte, notes *skipNotes) ([]repair, error) {
	if len(accepted) == 0 {
		return accepted, nil
	}
	root, callers, unread := module.Root, limit.Callers, limit.Unread
	cache := new(analysis.SyntaxCache)
	// trial analyzes one caller and returns how to check repairs in it.
	trial := func(opt analysis.Options, shared *Before) (func([]repair) bool, error) {
		opt.FixSources, opt.Rules, opt.Cases = true, nil, true
		if opt.Cache == nil {
			opt.Cache = cache
		}
		before, err := shared.analyze(ctx, opt)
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
			if a.fine, a.err = trial(opt, limit.Before); a.err == nil {
				a.all = a.fine(accepted)
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var checks []check
	for i, opt := range callers {
		if answers[i].err != nil {
			unread = append(unread, opt.Root)
			continue
		}
		checks = append(checks, check{answers[i].fine, answers[i].all, "it causes an error in " + notes.display(filepath.ToSlash(relativeRoot(root, opt.Root))) + ", which calls this module"})
	}
	// The module accepted all repairs together, but not yet a part of them.
	alone := sync.OnceValues(func() (func([]repair) bool, error) { return trial(module, nil) })
	checks = append(checks, check{func(repairs []repair) bool {
		fine, err := alone()
		return err == nil && fine(repairs)
	}, true, "it causes an error without another repair, which a caller of this module rules out"})
	accepted = settle(accepted, checks, notes.add)
	if len(unread) > 0 {
		for i := range accepted {
			notes.add(&accepted[i], "it cannot be checked in "+notes.display(filepath.ToSlash(relativeRoot(root, unread[0])))+", which calls this module")
		}
		return nil, ctx.Err()
	}
	return accepted, ctx.Err()
}

type check struct {
	fine   func([]repair) bool
	agreed bool // It accepts the present repairs.
	reason string
}

// settle drops repairs until all checks accept the rest together. One that is
// dropped can be what made another acceptable, so then all are asked again.
func settle(accepted []repair, checks []check, drop func(*repair, string)) []repair {
	for asked := false; ; asked = true {
		i := slices.IndexFunc(checks, func(c check) bool { return !c.agreed })
		if i < 0 {
			return accepted
		}
		c := &checks[i]
		if asked && c.fine(accepted) {
			c.agreed = true
			continue
		}
		// A later repair can depend on an earlier one, so try them in order.
		const maxTrials = 32
		kept := accepted[:0:0]
		for i, r := range accepted {
			if i < maxTrials && c.fine(append(slices.Clip(kept), r)) {
				kept = append(kept, r)
			} else {
				drop(&r, c.reason)
			}
		}
		if len(kept) < len(accepted) {
			for i := range checks {
				checks[i].agreed = false
			}
		}
		accepted, c.agreed = kept, true
	}
}

func relativeRoot(from, to string) string {
	if rel, err := filepath.Rel(from, to); err == nil {
		return rel
	}
	return to
}

// addsError compares by text, since edits move positions. What only some inputs
// lead to is a warning, and another input that leads to it counts as new. In the module itself a repair may have revealed it, such
// as by correcting the name of an input, so it counts outside of it only.
func addsError(before, after analysis.Report, own string) bool {
	type issue struct{ code, message, file string }
	key := func(d analysis.Diagnostic) (issue, bool) {
		message, _, conditional := strings.Cut(d.Message, ", when ")
		return issue{d.Code, message, d.Range.File}, d.Severity == "error" || conditional && path.Dir(d.Range.File) != own
	}
	type seen struct {
		issue
		when string
	}
	count, cases, more := map[issue]int{}, map[seen]bool{}, map[issue]int{}
	each := func(k issue, d analysis.Diagnostic, visit func(seen)) {
		for _, c := range d.Cases {
			when, _ := json.Marshal(c)
			visit(seen{k, string(when)})
		}
	}
	for _, d := range before.Diagnostics {
		if k, ok := key(d); ok {
			count[k]++
			more[k] += d.MoreCases
			each(k, d, func(s seen) { cases[s] = true })
		}
	}
	added := false
	for _, d := range after.Diagnostics {
		if k, ok := key(d); ok {
			count[k]--
			more[k] -= d.MoreCases
			each(k, d, func(s seen) { added = added || more[k] == 0 && !cases[s] })
			added = added || count[k] < 0 || more[k] < 0
		}
	}
	return added
}
