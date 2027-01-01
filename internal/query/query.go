// Package query implements immutable revisions with lazy dependency checking.
// Computed values must be immutable. All dependencies go through read, which
// must not be retained after the computation. Reads on one revision serialize.
package query

import (
	"context"
	"errors"
	"maps"
	"sync"
)

var ErrCycle = errors.New("cyclic query")

type Read[K comparable, V any] func(K) (V, error)
type Compute[K comparable, V any] func(context.Context, K, Read[K, V]) (V, error)
type entry[K comparable, V any] struct {
	value             V
	deps              []K
	changed, verified uint64
	input             bool
}
type Snapshot[K comparable, V any] struct {
	mu      sync.Mutex
	rev     uint64
	entries map[K]entry[K, V]
	compute Compute[K, V]
	equal   func(V, V) bool
}

func New[K comparable, V any](compute Compute[K, V], equal func(V, V) bool) *Snapshot[K, V] {
	return &Snapshot[K, V]{rev: 1, entries: make(map[K]entry[K, V]), compute: compute, equal: equal}
}

// With replaces inputs. A no-op edit preserves the snapshot and its cache.
func (s *Snapshot[K, V]) With(edits map[K]V) *Snapshot[K, V] {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s
	for k, v := range edits {
		if old, ok := s.entries[k]; ok && old.input && s.equal(old.value, v) {
			continue
		}
		if n == s {
			n = &Snapshot[K, V]{rev: s.rev + 1, entries: maps.Clone(s.entries), compute: s.compute, equal: s.equal}
		}
		n.entries[k] = entry[K, V]{value: v, changed: n.rev, verified: n.rev, input: true}
	}
	return n
}
func (s *Snapshot[K, V]) Get(ctx context.Context, k K) (V, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[k]; ok && (e.input || e.verified == s.rev) {
		if err := ctx.Err(); err != nil {
			var zero V
			return zero, err
		}
		return e.value, nil
	}
	e, err := s.ensure(ctx, k, make(map[K]bool))
	return e.value, err
}
func (s *Snapshot[K, V]) ensure(ctx context.Context, k K, busy map[K]bool) (entry[K, V], error) {
	var zero entry[K, V]
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	e, found := s.entries[k]
	if found && (e.input || e.verified == s.rev) {
		return e, nil
	}
	if busy[k] {
		return zero, ErrCycle
	}
	busy[k] = true
	defer delete(busy, k)
	dirty := !found
	for _, dep := range e.deps {
		d, err := s.ensure(ctx, dep, busy)
		if err != nil || d.changed > e.verified {
			dirty = true
			break
		}
	}
	if dirty {
		var deps []K
		v, err := s.compute(ctx, k, func(dep K) (V, error) {
			deps = append(deps, dep)
			d, err := s.ensure(ctx, dep, busy)
			return d.value, err
		})
		if err != nil {
			delete(s.entries, k) // A reader may have used the failure, so the next value is new.
			return zero, err
		}
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if !found || !s.equal(e.value, v) {
			e.changed = s.rev
		}
		e.value = v
		e.deps = deps
	}
	e.verified = s.rev
	s.entries[k] = e
	return e, nil
}
