package provider

// @ ensures result == (min <= n && n <= max)
func inRange(n, min, max int64) (result bool) {
	return n >= min && n <= max
}

// @ requires 0 <= low && low <= high
// @ ensures bad == (high < 1 || (exact && low > 1))
// @ ensures !bad ==> (maybe == (low == 0 || (exact && high > 1)))
// @ ensures !(bad && maybe)
func cardinality(low, high int, exact bool) (bad, maybe bool) {
	if high == 0 || (exact && low >= 2) {
		return true, false
	}
	return false, low < 1 || (exact && high >= 2)
}
