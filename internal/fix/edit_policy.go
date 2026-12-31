package fix

type Span struct{ Start, End int }

type change struct {
	Span
	text string
}

// @ requires a.Start <= a.End && b.Start <= b.End
// @ ensures a.Start == b.Start ==> conflict
// @ ensures a.Start < b.Start ==> (conflict == (b.Start < a.End))
// @ ensures b.Start < a.Start ==> (conflict == (a.Start < b.End))
func overlaps(a, b Span) (conflict bool) {
	if a.Start == b.Start {
		return true
	}
	if a.Start > b.Start {
		a, b = b, a
	}
	return b.Start < a.End
}

// @ ghost
// @ decreases
// @ pure func orderedConflict(a, b Span) bool {
// @     return (a.Start <= b.Start && b.Start < a.End) || (b.Start <= a.Start && a.Start < b.End) || a.Start == b.Start
// @ }

// @ requires acc(a, 1/2) && acc(b, 1/2)
// @ requires len(a) <= 2147483647 && len(b) <= 2147483647
// @ requires forall i int :: {&a[i]} 0 <= i && i < len(a) ==> a[i].Start <= a[i].End
// @ requires forall i int :: {&b[i]} 0 <= i && i < len(b) ==> b[i].Start <= b[i].End
// @ requires forall i, j int :: {&a[i], &a[j]} 0 <= i && i <= j && j < len(a) ==> a[i].Start <= a[j].Start
// @ requires forall i, j int :: {&b[i], &b[j]} 0 <= i && i <= j && j < len(b) ==> b[i].Start <= b[j].Start
// @ ensures acc(a, 1/2) && acc(b, 1/2)
// @ ensures !conflict ==> (forall i, j int :: {&a[i], &b[j]} 0 <= i && i < len(a) && 0 <= j && j < len(b) ==> !orderedConflict(a[i].Span, b[j].Span))
// @ ensures conflict ==> (exists i, j int :: {&a[i], &b[j]} 0 <= i && i < len(a) && 0 <= j && j < len(b) && orderedConflict(a[i].Span, b[j].Span))
func changesConflict(a, b []change) (conflict bool) {
	i, j := 0, 0
	// @ invariant acc(a, 1/2) && acc(b, 1/2)
	// @ invariant 0 <= i && i <= len(a) && 0 <= j && j <= len(b)
	// @ invariant forall x int :: {&a[x]} 0 <= x && x < len(a) ==> a[x].Start <= a[x].End
	// @ invariant forall y int :: {&b[y]} 0 <= y && y < len(b) ==> b[y].Start <= b[y].End
	// @ invariant forall x, y int :: {&a[x], &a[y]} 0 <= x && x <= y && y < len(a) ==> a[x].Start <= a[y].Start
	// @ invariant forall x, y int :: {&b[x], &b[y]} 0 <= x && x <= y && y < len(b) ==> b[x].Start <= b[y].Start
	// @ invariant forall x, y int :: {&a[x], &b[y]} 0 <= x && x < len(a) && 0 <= y && y < len(b) && (x < i || y < j) ==> !orderedConflict(a[x].Span, b[y].Span)
	// @ decreases len(a)-i, len(b)-j
	for i < len(a) && j < len(b) {
		if overlaps(a[i].Span, b[j].Span) {
			// @ assert orderedConflict(a[i].Span, b[j].Span)
			return true
		}
		if a[i].Start < b[j].Start {
			i++
		} else {
			j++
		}
	}
	return false
}

// @ requires acc(src, 1/2) && acc(dst)
// @ requires 0 <= from && from <= to && to <= len(src)
// @ requires integer(len(dst)) + integer(to-from) <= 2147483647
// @ ensures acc(src, 1/2) && acc(out)
// @ ensures len(out) == len(dst) + (to-from)
// @ ensures forall k int :: {&out[k]} 0 <= k && k < len(dst) ==> out[k] == old(dst[k])
// @ ensures forall k int :: {&out[k]} len(dst) <= k && k < len(out) ==> out[k] == old(src[from+(k-len(dst))])
func keepGap(dst, src []byte, from, to int) (out []byte) {
	gap := src[from:to]
	// @ assert forall k int :: {&gap[k]} 0 <= k && k < len(gap) ==> &gap[k] == &src[from+k]
	// @ assert forall k int :: {&gap[k]} 0 <= k && k < len(gap) ==> acc(&gap[k], 1/2)
	return append( /*@ perm(1)/2, @*/ dst, gap...)
}
