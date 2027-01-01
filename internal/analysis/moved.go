package analysis

import (
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

func (m *module) stateAddress(b *hcl.Block, attr *hcl.Attribute, name, code string, scope bindings) stateAddress {
	if attr == nil {
		m.addDetails(provider.Details{Expected: name + " address"}, code, "error", "Missing "+name+" address", b.DefRange)
		return nil
	}
	a, badKey := parseStateAddress(m.addressTraversal(attr.Expr, scope))
	if badKey != nil {
		expected := "unmarked string or non-negative integer"
		if code == "TFCK_IMPORT" {
			expected += " using only each.key or each.value as references and no function calls"
		}
		m.addDetails(provider.Details{Expected: expected}, code, "error", "Invalid instance key", *badKey)
	} else if a == nil {
		m.addDetails(provider.Details{Expected: "resource or module address"}, code, "error", "Invalid "+name+" address", attr.Expr.Range())
	}
	return a
}

// misspelledType warns about a source address that can never match an object.
// Terraform ignores such a block without a message. A type without a similar
// name may have existed in an older version of the provider.
func (m *module) misspelledType(a stateAddress, code string, r hcl.Range) {
	if a.moduleOnly() || strings.HasPrefix(a.last().name, "data.") || strings.HasPrefix(a.last().name, "ephemeral.") {
		return
	}
	typ, _, _ := strings.Cut(a.last().name, ".")
	details, missing := m.Provider.MissingType(provider.ResourceKey(m.resourceProvider(typ, nil), typ))
	if missing && details.Suggestion != "" {
		details.Actual = typ
		m.addDetails(details, code, "warning", "The provider has no such resource type, so this block has no effect", r)
	}
}

func (m *module) checkRemoved(b *hcl.Block) {
	from := attributes(b.Body)["from"]
	a := m.stateAddress(b, from, "from", "TFCK_REMOVED", nil)
	if a == nil {
		return
	}
	r := from.Expr.Range()
	kind := "resource"
	if a.moduleOnly() {
		kind = "module"
	}
	if strings.HasPrefix(a.last().name, "data.") || strings.HasPrefix(a.last().name, "ephemeral.") || slices.ContainsFunc(a, func(s addressStep) bool { return s.key != cty.NilVal }) {
		m.addDetails(provider.Details{Expected: "unindexed managed resource or module address"}, "TFCK_REMOVED", "error", "Invalid removed target", r)
		return
	}
	m.misspelledType(a, "TFCK_REMOVED", r)
	if _, d, uncertain := m.lookupAddress(a, true, true); d != nil {
		m.addDetails(provider.Details{Expected: "no declaration at the removed address", Actual: kind + " declaration", Suggestion: "Remove the declaration or the removed block."}, "TFCK_REMOVED", "error", "Removed "+kind+" still exists", r, d.pos)
	} else if uncertain {
		m.add("TFCK_SCOPE", "deferred", "Removed target could not be checked because its module is unavailable", r)
	}
}

type moveStatement struct {
	from, to        stateAddress
	fromPos, toPos  hcl.Range
	whole           bool
	scope, possible int
}

func (m *module) collectMoves(moves *[]moveStatement) {
	prior := m.possible
	m.possible = m.virtual
	defer func() { m.possible = prior }()
	for _, b := range m.stateBlocks {
		if b.Type != "moved" {
			continue
		}
		attrs := attributes(b.Body)
		from := m.stateAddress(b, attrs["from"], "from", "TFCK_MOVED", nil)
		to := m.stateAddress(b, attrs["to"], "to", "TFCK_MOVED", nil)
		if from == nil || to == nil {
			continue
		}
		f, t := attrs["from"].Expr.Range(), attrs["to"].Expr.Range()
		if from.moduleOnly() != to.moduleOnly() {
			m.addDetails(provider.Details{Expected: "two resources or two modules"}, "TFCK_MOVED", "error", "Incompatible moved addresses", t, f)
			continue
		}
		if from.identity() == to.identity() {
			m.addDetails(provider.Details{Expected: "different source and destination addresses", Actual: "the same address"}, "TFCK_MOVED", "error", "Redundant move statement", t, f)
			continue
		}
		m.misspelledType(from, "TFCK_MOVED", f)
		whole := from.last().key == cty.NilVal && to.last().key == cty.NilVal
		if _, d, uncertain := m.lookupAddress(from, false, whole); d != nil {
			m.addDetails(provider.Details{Expected: "no object at the moved source", Actual: "source still declared", Suggestion: "Remove or rename the source declaration, or remove the moved block."}, "TFCK_MOVED", "error", "Moved object still exists", f, d.pos, t)
		} else if uncertain {
			m.add("TFCK_SCOPE", "deferred", "Moved source could not be checked because its module or instance keys are unknown", f)
		}
		*moves = append(*moves, moveStatement{append(slices.Clone(m.instancePath), from...), append(slices.Clone(m.instancePath), to...), f, t, whole, len(m.instancePath), m.virtual})
	}
	for _, child := range m.children {
		if !child.dormant {
			child.collectMoves(moves)
		}
	}
}

func (m *module) checkMoves() {
	var moves []moveStatement
	m.collectMoves(&moves)
	prior := m.possible
	defer func() { m.possible = prior }()
	froms, tos := map[string]int{}, map[string]int{}
	unique := moves[:0]
	for _, move := range moves {
		from, to := move.from.identity(), move.to.identity()
		// Whole-object endpoints are a different match from an unkeyed instance.
		if move.whole {
			from += "*"
			to += "*"
		}
		f, sameFrom := froms[from]
		t, sameTo := tos[to]
		if sameFrom && sameTo && f == t {
			continue // Terraform accepts identical statements.
		}
		m.possible = move.possible
		if sameFrom {
			m.addDetails(provider.Details{Expected: "one destination per source"}, "TFCK_MOVED", "error", "Ambiguous move statements: conflicting destinations", move.fromPos, unique[f].fromPos)
		} else if sameTo {
			m.addDetails(provider.Details{Expected: "one source per destination"}, "TFCK_MOVED", "error", "Ambiguous move statements: conflicting sources", move.toPos, unique[t].toPos)
		} else {
			froms[from], tos[to] = len(unique), len(unique)
			unique = append(unique, move)
		}
	}
	// Terraform orders statements before applying them to instances. Their
	// declaration module paths therefore match regardless of instance keys.
	graph := unique[:0]
	seen := map[string]bool{}
	for _, move := range unique {
		for i := range move.scope {
			move.from[i].key, move.to[i].key = cty.DynamicVal, cty.DynamicVal
		}
		key := move.from.identity() + " -> " + move.to.identity()
		if !seen[key] {
			graph = append(graph, move)
			seen[key] = true
		}
	}
	m.checkMoveCycles(graph)
}

func (m *module) checkMoveCycles(moves []moveStatement) {
	state := make([]uint8, len(moves))
	budget := 250000
	var visit func(int, int)
	visit = func(i, possible int) {
		state[i] = 1
		a := moves[i]
		possible = max(possible, a.possible)
		for j, b := range moves {
			budget--
			if budget <= 0 || m.ctx.Err() != nil {
				return
			}
			if i == j || state[j] == 2 || !moveDependsOn(a, b) {
				continue
			}
			if state[j] == 1 {
				m.possible = possible
				m.addDetails(provider.Details{Expected: "moves ending at a final destination"}, "TFCK_MOVED", "error", "Cyclic dependency in move statements", a.fromPos, b.toPos)
			} else {
				visit(j, possible)
			}
		}
		state[i] = 2
	}
	for i := range moves {
		if state[i] == 0 {
			visit(i, 0)
		}
		if budget <= 0 {
			m.add("TFCK_SCOPE", "deferred", "Move cycle check exceeded its comparison budget", moves[i].toPos)
			break
		}
	}
}

func prefixMoveMatches(prefix, address stateAddress, wholePrefix, wholeAddress bool) bool {
	for i, p := range prefix {
		a := address[i]
		if p.name != a.name || !(p.key.RawEquals(a.key) || p.key == cty.DynamicVal || a.key == cty.DynamicVal || i == len(prefix)-1 && wholePrefix || i == len(address)-1 && wholeAddress) {
			return false
		}
	}
	return true
}

// A whole resource contains its individual instances; a module contains
// resources and calls below it.
func moveNested(inner, outer stateAddress, innerWhole, outerWhole bool) bool {
	if outer.moduleOnly() {
		return len(outer) < len(inner) && prefixMoveMatches(outer, inner, outerWhole, innerWhole)
	}
	return len(outer) == len(inner) && outerWhole && !innerWhole && !inner.moduleOnly() && prefixMoveMatches(outer, inner, true, true)
}

func moveDependsOn(a, b moveStatement) bool {
	if len(a.from) == len(b.to) && a.from.moduleOnly() == b.to.moduleOnly() {
		if a.from.moduleOnly() {
			if prefixMoveMatches(a.from, b.to, a.whole, b.whole) {
				return true
			}
		} else if a.whole == b.whole && prefixMoveMatches(a.from, b.to, a.whole, b.whole) {
			return true
		}
	}
	if a.scope < b.scope && a.from.moduleOnly() && a.to.moduleOnly() && len(a.from) == len(a.to) &&
		prefixMoveMatches(a.from, a.to, true, true) {
		return false // Nested statements run after a module reindex, not before it.
	}
	return moveNested(a.from, b.to, a.whole, b.whole) || moveNested(a.to, b.to, a.whole, b.whole) ||
		moveNested(b.from, a.from, b.whole, a.whole) || moveNested(b.to, a.from, b.whole, a.whole)
}
