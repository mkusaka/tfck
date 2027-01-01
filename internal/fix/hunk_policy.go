package fix

// lineChange replaces the lines from first up to end, counted from zero.
type lineChange struct {
	first, end int
	text       []string
}

// nextHunk groups the first edits that share context lines: the hunk shows the
// lines from first up to end and holds last edits. Hunks never overlap, which
// patch programs rely on.
// @ requires 0 < len(edits) && len(edits) <= 1073741823 && lines <= 1073741823
// @ requires acc(edits, 1/8)
// @ requires forall j int :: {&edits[j]} 0 <= j && j < len(edits) ==> 0 <= edits[j].first && edits[j].first <= edits[j].end && edits[j].end <= lines
// @ requires forall a, b int :: {&edits[a], &edits[b]} 0 <= a && a < b && b < len(edits) ==> edits[a].end <= edits[b].first
// @ ensures acc(edits, 1/8)
// @ ensures 0 < last && last <= len(edits)
// @ ensures 0 <= first && first <= edits[0].first && edits[last-1].end <= end && end <= lines
// @ ensures first == 0 || first == edits[0].first-3
// @ ensures end == lines || end == edits[last-1].end+3
// @ ensures last < len(edits) ==> end < edits[last].first-3
func nextHunk(edits []lineChange, lines int) (first, end, last int) {
	if edits[0].first > 3 {
		first = edits[0].first - 3
	}
	// @ invariant acc(edits, 1/8)
	// @ invariant forall j int :: {&edits[j]} 0 <= j && j < len(edits) ==> 0 <= edits[j].first && edits[j].first <= edits[j].end && edits[j].end <= lines
	// @ invariant forall a, b int :: {&edits[a], &edits[b]} 0 <= a && a < b && b < len(edits) ==> edits[a].end <= edits[b].first
	// @ invariant 0 <= last && last <= len(edits) && 0 < len(edits)
	// @ invariant 0 <= first && first <= edits[0].first && (first == 0 || first == edits[0].first-3)
	// @ invariant last > 0 ==> edits[last-1].end <= end && end <= lines
	// @ invariant last > 0 ==> end == lines || end == edits[last-1].end+3
	// @ decreases len(edits) - last
	for last < len(edits) {
		if last > 0 && edits[last].first-3 > end {
			return first, end, last
		}
		end = lines
		if edits[last].end+3 < lines {
			end = edits[last].end + 3
		}
		last++
	}
	return first, end, last
}
