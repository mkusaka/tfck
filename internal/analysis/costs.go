package analysis

import (
	"cmp"
	"fmt"
	"io"
	"path"
	"slices"
	"sync"
	"time"
)

// Costs collects how often each declaration is evaluated and how long that
// takes, over all roots and cases of a command. The same code in copies of a
// module counts as one.
type Costs struct {
	mu sync.Mutex
	by map[string]*cost
	// Whether a resource was checked with the values of an instance. Otherwise
	// each analysis found that it has none, and little is said about its body.
	// A mistake in the evaluation of count or for_each can be the reason.
	instances map[string]bool
}

type cost struct {
	name  string
	times int
	own   time.Duration // Without the declarations that it refers to.
}

// measure starts the clock for a declaration and returns what stops it.
func (m *module) measure(k string, d *decl) func() {
	start, outer := time.Now(), m.inner
	m.inner = 0
	return func() {
		total := time.Since(start)
		own := total - m.inner
		m.inner = outer + total
		name := declarationName(k, d)
		c := m.Disk.Costs
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.by == nil {
			c.by = map[string]*cost{}
		}
		if c.by[name] == nil {
			c.by[name] = &cost{name: name}
		}
		c.by[name].times++
		c.by[name].own += own
	}
}

func declarationName(k string, d *decl) string {
	file := d.pos.Filename
	return fmt.Sprintf("%s:%d %s", path.Join(path.Base(path.Dir(file)), path.Base(file)), d.pos.Start.Line, k)
}

func (c *Costs) instance(k string, d *decl, exists bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.instances == nil {
		c.instances = map[string]bool{}
	}
	name := declarationName(k, d)
	c.instances[name] = c.instances[name] || exists
}

// Print lists the n declarations that took the most time, and the resources
// that have no instance in any analysis.
func (c *Costs) Print(w io.Writer, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	all := make([]*cost, 0, len(c.by))
	var sum time.Duration
	for _, x := range c.by {
		all = append(all, x)
		sum += x.own
	}
	slices.SortFunc(all, func(a, b *cost) int { return cmp.Or(cmp.Compare(b.own, a.own), cmp.Compare(a.name, b.name)) })
	fmt.Fprintf(w, "%10s %6s %7s %10s  %s\n", "own time", "share", "times", "each", "declaration")
	for _, x := range all[:min(n, len(all))] {
		fmt.Fprintf(w, "%10s %5.1f%% %7d %10s  %s\n", x.own.Round(time.Microsecond), 100*float64(x.own)/float64(max(sum, 1)), x.times, (x.own / time.Duration(x.times)).Round(time.Microsecond), x.name)
	}
	var empty []string
	for name, exists := range c.instances {
		if !exists {
			empty = append(empty, name)
		}
	}
	slices.Sort(empty)
	fmt.Fprintf(w, "%d resources, %d of them without instances\n", len(c.instances), len(empty))
	for _, name := range empty {
		fmt.Fprintf(w, "no instances: %s\n", name)
	}
}
