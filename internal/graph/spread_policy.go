// Package graph holds the closure used for changed modules and assumed inputs.
package graph

// An Edge says that From depends on To.
type Edge struct{ From, To int }

// Spread marks every dependent of an affected node, directly or
// through others. The marks at the end are closed under edges, so no
// dependent is missed.
// @ requires acc(affected) && acc(edges, 1/2) && len(edges) <= 2147483646
// @ requires forall k int :: {&edges[k]} 0 <= k && k < len(edges) ==> 0 <= edges[k].From && edges[k].From < len(affected) && 0 <= edges[k].To && edges[k].To < len(affected)
// @ ensures acc(affected) && acc(edges, 1/2)
// @ ensures forall k int :: {&edges[k]} 0 <= k && k < len(edges) ==> edges[k] == old(edges[k])
// @ ensures forall d int :: {&affected[d]} 0 <= d && d < len(affected) ==> (old(affected[d]) ==> affected[d])
// @ ensures forall k int :: {&edges[k]} 0 <= k && k < len(edges) ==> (affected[edges[k].To] ==> affected[edges[k].From])
func Spread(affected []bool, edges []Edge) {
	changed := true
	// @ invariant acc(affected) && acc(edges, 1/2)
	// @ invariant forall k int :: {&edges[k]} 0 <= k && k < len(edges) ==> edges[k] == old(edges[k])
	// @ invariant forall k int :: {&edges[k]} 0 <= k && k < len(edges) ==> 0 <= edges[k].From && edges[k].From < len(affected) && 0 <= edges[k].To && edges[k].To < len(affected)
	// @ invariant forall d int :: {&affected[d]} 0 <= d && d < len(affected) ==> (old(affected[d]) ==> affected[d])
	// @ invariant !changed ==> (forall k int :: {&edges[k]} 0 <= k && k < len(edges) ==> (affected[edges[k].To] ==> affected[edges[k].From]))
	for changed {
		changed = false
		// @ invariant 0 <= i && i <= len(edges)
		// @ invariant acc(affected) && acc(edges, 1/2)
		// @ invariant forall k int :: {&edges[k]} 0 <= k && k < len(edges) ==> edges[k] == old(edges[k])
		// @ invariant forall k int :: {&edges[k]} 0 <= k && k < len(edges) ==> 0 <= edges[k].From && edges[k].From < len(affected) && 0 <= edges[k].To && edges[k].To < len(affected)
		// @ invariant forall d int :: {&affected[d]} 0 <= d && d < len(affected) ==> (old(affected[d]) ==> affected[d])
		// @ invariant !changed ==> (forall k int :: {&edges[k]} 0 <= k && k < i ==> (affected[edges[k].To] ==> affected[edges[k].From]))
		for i := 0; i < len(edges); i++ {
			if affected[edges[i].To] && !affected[edges[i].From] {
				affected[edges[i].From] = true
				changed = true
			}
		}
	}
}
