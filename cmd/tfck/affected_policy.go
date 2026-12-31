package main

type callEdge struct{ from, to int }

// spreadAffected marks every caller of an affected directory, directly or
// through other modules. The marks at the end are closed under calls, so no
// affected caller is missed.
// @ requires acc(affected) && acc(calls, 1/2) && len(calls) <= 2147483646
// @ requires forall k int :: {&calls[k]} 0 <= k && k < len(calls) ==> 0 <= calls[k].from && calls[k].from < len(affected) && 0 <= calls[k].to && calls[k].to < len(affected)
// @ ensures acc(affected) && acc(calls, 1/2)
// @ ensures forall k int :: {&calls[k]} 0 <= k && k < len(calls) ==> calls[k] == old(calls[k])
// @ ensures forall d int :: {&affected[d]} 0 <= d && d < len(affected) ==> (old(affected[d]) ==> affected[d])
// @ ensures forall k int :: {&calls[k]} 0 <= k && k < len(calls) ==> (affected[calls[k].to] ==> affected[calls[k].from])
func spreadAffected(affected []bool, calls []callEdge) {
	changed := true
	// @ invariant acc(affected) && acc(calls, 1/2)
	// @ invariant forall k int :: {&calls[k]} 0 <= k && k < len(calls) ==> calls[k] == old(calls[k])
	// @ invariant forall k int :: {&calls[k]} 0 <= k && k < len(calls) ==> 0 <= calls[k].from && calls[k].from < len(affected) && 0 <= calls[k].to && calls[k].to < len(affected)
	// @ invariant forall d int :: {&affected[d]} 0 <= d && d < len(affected) ==> (old(affected[d]) ==> affected[d])
	// @ invariant !changed ==> (forall k int :: {&calls[k]} 0 <= k && k < len(calls) ==> (affected[calls[k].to] ==> affected[calls[k].from]))
	for changed {
		changed = false
		// @ invariant 0 <= i && i <= len(calls)
		// @ invariant acc(affected) && acc(calls, 1/2)
		// @ invariant forall k int :: {&calls[k]} 0 <= k && k < len(calls) ==> calls[k] == old(calls[k])
		// @ invariant forall k int :: {&calls[k]} 0 <= k && k < len(calls) ==> 0 <= calls[k].from && calls[k].from < len(affected) && 0 <= calls[k].to && calls[k].to < len(affected)
		// @ invariant forall d int :: {&affected[d]} 0 <= d && d < len(affected) ==> (old(affected[d]) ==> affected[d])
		// @ invariant !changed ==> (forall k int :: {&calls[k]} 0 <= k && k < i ==> (affected[calls[k].to] ==> affected[calls[k].from]))
		for i := 0; i < len(calls); i++ {
			if affected[calls[i].to] && !affected[calls[i].from] {
				affected[calls[i].from] = true
				changed = true
			}
		}
	}
}
