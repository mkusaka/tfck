package fix

// gapStep moves the view of a span past one edit. Edits come in order, and
// delta is what the edits before have added to the text. The result says that
// the edit touches the span (conflict), that the span lies before it (done), or
// else how far the text behind the edit has moved.
// @ requires 0 <= s.Start && s.Start <= s.End && s.End <= 1073741823
// @ requires 0 <= edit.Start && edit.Start <= edit.End && edit.End <= 1073741823 && 0 <= length && length <= 1073741823
// @ requires -edit.Start <= delta && delta <= 1073741823
// @ ensures conflict == !(s.End <= edit.Start+delta && s.Start < edit.Start+delta || edit.Start+delta+length <= s.Start && edit.Start+delta < s.Start)
// @ ensures done ==> !conflict && s.End-delta <= edit.Start && next == delta
// @ ensures !done && !conflict ==> next == delta+length-(edit.End-edit.Start) && edit.End+next <= s.Start
// @ ensures !done && !conflict ==> -edit.End <= next && next <= s.Start
func gapStep(s, edit Span, length, delta int) (next int, done, conflict bool) {
	start := edit.Start + delta
	end := start + length
	if overlaps(s, Span{start, end}) {
		return delta, false, true
	}
	if s.Start < start {
		return delta, true, false
	}
	return delta + length - (edit.End - edit.Start), false, false
}

// projectGap maps a span behind edits back to the text before them. It succeeds
// only if the span lies in one gap between edits, whose bytes are the same in
// both texts. The result has the same length and lies in the same gap.
// @ requires 0 <= s.Start && s.Start <= s.End && s.End <= 1073741823 && len(edits) <= 1073741823
// @ requires acc(edits, 1/8)
// @ requires forall j int :: {&edits[j]} 0 <= j && j < len(edits) ==> 0 <= edits[j].Start && edits[j].Start <= edits[j].End && edits[j].End <= 1073741823 && len(edits[j].text) <= 1073741823
// @ requires forall a, b int :: {&edits[a], &edits[b]} 0 <= a && a < b && b < len(edits) ==> edits[a].End <= edits[b].Start
// @ ensures acc(edits, 1/8)
// @ ensures ok ==> out.End-out.Start == s.End-s.Start
// @ ensures ok ==> 0 <= gap && gap <= len(edits)
// @ ensures ok && gap > 0 ==> edits[gap-1].End <= out.Start
// @ ensures ok && gap < len(edits) ==> out.End <= edits[gap].Start
// @ ensures len(edits) == 0 ==> ok && out == s
func projectGap(s Span, edits []change) (out Span /*@ , ghost gap int @*/, ok bool) {
	delta := 0
	// @ invariant acc(edits, 1/8)
	// @ invariant forall j int :: {&edits[j]} 0 <= j && j < len(edits) ==> 0 <= edits[j].Start && edits[j].Start <= edits[j].End && edits[j].End <= 1073741823 && len(edits[j].text) <= 1073741823
	// @ invariant forall a, b int :: {&edits[a], &edits[b]} 0 <= a && a < b && b < len(edits) ==> edits[a].End <= edits[b].Start
	// @ invariant 0 <= i && i <= len(edits)
	// @ invariant i == 0 ==> delta == 0
	// @ invariant i > 0 ==> -edits[i-1].End <= delta && edits[i-1].End+delta <= s.Start
	// @ decreases len(edits) - i
	for i := 0; i < len(edits); i++ {
		next, done, conflict := gapStep(s, edits[i].Span, len(edits[i].text), delta)
		if conflict {
			return Span{} /*@ , 0 @*/, false
		}
		if done {
			return Span{s.Start - delta, s.End - delta} /*@ , i @*/, true
		}
		delta = next
	}
	return Span{s.Start - delta, s.End - delta} /*@ , len(edits) @*/, true
}
