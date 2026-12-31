package lsp

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mkusaka/tfck/internal/graph"
)

// idleness explains why a declaration has no effect.
type idleness struct {
	reason string
	// dead code could go. An input that no caller sets is still read.
	dead bool
}

// Unused lists by directory and address what the configuration has no use
// for. The empty address stands for the module itself.
func (w *Workspace) Unused() map[string]map[string]string {
	out := map[string]map[string]string{}
	for dir, found := range w.p.unused() {
		out[dir] = map[string]string{}
		for key, x := range found {
			out[dir][key] = x.reason
		}
	}
	return out
}

// moduleUse is what the callers of a module do with it.
type moduleUse struct {
	called    bool
	unclear   bool // A caller passes the whole object on, or cannot be read.
	set, read map[string]bool
}

func (p *project) unused() map[string]map[string]idleness {
	if p.idle != nil {
		return p.idle
	}
	p.idle = map[string]map[string]idleness{}
	uses := map[string]*moduleUse{}
	use := func(dir string) *moduleUse {
		if uses[dir] == nil {
			uses[dir] = &moduleUse{set: map[string]bool{}, read: map[string]bool{}}
		}
		return uses[dir]
	}
	family := map[string]bool{} // Directories with a called module directly below.
	for _, dir := range p.directories() {
		m := p.module(dir)
		calls := map[string]*moduleUse{}
		for _, name := range m.names {
			for _, c := range m.files[name].calls {
				child := callee(dir, c)
				if child == "" || child == dir {
					continue
				}
				u := use(child)
				calls[c.name] = u
				if !isTest(name) {
					u.called, family[filepath.Dir(child)] = true, true
				}
				u.unclear = u.unclear || strings.HasSuffix(name, ".json")
				for _, a := range c.arguments {
					u.set[a.name] = true
				}
			}
		}
		for _, name := range m.names {
			idx := m.files[name]
			for _, o := range idx.outputs {
				if u := calls[o.call]; u != nil {
					u.read[o.name] = true
				}
			}
			for _, s := range idx.symbols {
				kind, rest, _ := strings.Cut(s.name, ".")
				switch {
				case s.decl:
				case kind == "module" && calls[rest] != nil && !idx.selects(s.end):
					calls[rest].unclear = true
				case kind == "output" && isTest(name):
					use(dir).read[rest] = true
				case kind == "var" && !isConfig(name):
					use(dir).set[rest] = true
				}
			}
		}
	}
	facts := map[string]*moduleFacts{}
	for _, dir := range p.directories() {
		facts[dir] = p.facts(dir)
	}
	unread := idleReferences(facts)
	for _, dir := range p.directories() {
		if p.ctx.Err() != nil {
			break
		}
		if found := facts[dir].idle(unread[dir], use(dir), family[filepath.Dir(dir)]); len(found) > 0 {
			p.idle[dir] = found
		}
	}
	return p.idle
}

// consumer is what a value flows into: a local, or an input of a called
// module. The zero value stands for anything else, which counts as a use.
type consumer struct{ dir, key, name string }

type moduleFacts struct {
	opaque   bool // Not all references are known.
	root     bool
	declared map[string][]*blockNode
	uses     map[string][]consumer // By the address that is referred to.
}

func (p *project) facts(dir string) *moduleFacts {
	m := p.module(dir)
	out := &moduleFacts{declared: map[string][]*blockNode{}, uses: map[string][]consumer{}}
	out.opaque = slices.ContainsFunc(m.names, func(name string) bool { return isConfig(name) && strings.HasSuffix(name, ".json") })
	out.root = slices.ContainsFunc(m.names, func(name string) bool { return !isConfig(name) && !isTest(name) }) // Has variable files.
	if _, err := os.Stat(filepath.Join(dir, ".terraform.lock.hcl")); err == nil {
		out.root = true
	}
	type flow struct {
		start, end int
		into       consumer
	}
	flows := map[string][]flow{} // By file.
	for _, n := range p.nodes("", dir) {
		if n.key != "" {
			out.declared[n.key] = append(out.declared[n.key], n)
		}
		switch {
		case n.local != nil:
			flows[n.file] = append(flows[n.file], flow{n.start(), n.end, consumer{dir, n.key, n.key}})
		case n.parent != nil:
			out.root = out.root || n.parent.block.Type == "terraform" && slices.Contains([]string{"backend", "cloud", "state_store"}, n.block.Type)
		case n.block.Type == "provider":
			out.root = true
		case n.block.Type == "variable":
			// Its own validation does not use it.
			flows[n.file] = append(flows[n.file], flow{n.start(), n.end, consumer{dir, n.key, n.key}})
		case n.block.Type == "module":
			attrs := n.attributes()
			source := ""
			if attrs["source"] != nil {
				source, _ = literal(attrs["source"].Expr)
			}
			child := callee(dir, moduleCall{source: source})
			for name, a := range attrs {
				if child != "" && !slices.Contains([]string{"source", "version", "providers", "for_each", "count", "depends_on"}, name) {
					flows[n.file] = append(flows[n.file], flow{a.Range.Start.Byte, a.Range.End.Byte, consumer{child, "var." + name, n.key + "." + name}})
				}
			}
		}
	}
	for _, name := range m.names {
		if !isConfig(name) {
			continue
		}
		idx := m.files[name]
		for _, s := range idx.symbols {
			if s.decl || slices.ContainsFunc(idx.state, func(r extentRange) bool { return r.contains(s.start) }) {
				continue
			}
			into := consumer{}
			for _, f := range flows[name] {
				if f.start <= s.start && s.start < f.end {
					into = f.into
				}
			}
			if into != (consumer{dir, s.name, s.name}) {
				out.uses[s.name] = append(out.uses[s.name], into)
			}
		}
	}
	return out
}

// idleReferences finds the declarations whose value goes nowhere, over any
// number of locals and modules, with the first one that it goes to in vain.
func idleReferences(facts map[string]*moduleFacts) map[string]map[string]consumer {
	type place struct{ dir, key string }
	index := map[place]int{}
	var live []bool
	number := func(at place) int {
		i, ok := index[at]
		if !ok {
			i = len(live)
			index[at], live = i, append(live, false)
		}
		return i
	}
	var flows []graph.Edge // A declaration is used if one that it flows into is.
	for dir, f := range facts {
		for key, consumers := range f.uses {
			from := number(place{dir, key})
			for _, c := range consumers {
				if to := facts[c.dir]; c.key == "" || to == nil || to.opaque || to.declared[c.key] == nil {
					live[from] = true
				} else {
					flows = append(flows, graph.Edge{From: from, To: number(place{c.dir, c.key})})
				}
			}
		}
	}
	graph.Spread(live, flows)
	out := map[string]map[string]consumer{}
	for dir, f := range facts {
		out[dir] = map[string]consumer{}
		for key := range f.declared {
			kind, _, _ := strings.Cut(key, ".")
			if i, used := index[place{dir, key}]; (kind == "var" || kind == "local" || kind == "data") && !(used && live[i]) {
				out[dir][key] = consumer{}
				if uses := f.uses[key]; len(uses) > 0 {
					out[dir][key] = uses[0]
				}
			}
		}
	}
	return out
}

func (f *moduleFacts) idle(unread map[string]consumer, u *moduleUse, siblings bool) map[string]idleness {
	if f.opaque {
		return nil
	}
	out := map[string]idleness{}
	for key, declared := range f.declared {
		kind, name, _ := strings.Cut(key, ".")
		into, idle := unread[key]
		switch {
		case idle && into.key != "":
			out[key] = idleness{key + " is never used: it only goes to " + into.name + ", which is not used either", true}
		case idle:
			out[key] = idleness{key + " is never used", true}
		case !u.called || u.unclear:
		case kind == "var" && !u.set[name] && slices.ContainsFunc(declared, func(n *blockNode) bool { return n.attributes()["default"] != nil }):
			out[key] = idleness{"No caller in this repository sets " + key + ", so it always has its default", false}
		case kind == "output" && !u.read[name]:
			out[key] = idleness{"No caller in this repository reads " + key, true}
		}
	}
	if siblings && !u.called && !f.root {
		out[""] = idleness{"Nothing in this repository calls this module, unlike others next to it", true}
	}
	return out
}

// selects reports whether one attribute follows a module, perhaps after an
// instance key. Otherwise the whole object is passed on.
func (idx *index) selects(end int) bool {
	rest := idx.text[end:]
	if strings.HasPrefix(rest, "[") {
		depth := 0
		i := strings.IndexFunc(rest, func(r rune) bool {
			switch r {
			case '[':
				depth++
			case ']':
				depth--
			}
			return depth == 0
		})
		rest = rest[i+1:]
	}
	return len(rest) > 1 && rest[0] == '.' && rest[1] != '*'
}
