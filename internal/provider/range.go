package provider

// @ ensures result == (min <= n && n <= max)
func inRange(n, min, max int64) (result bool) {
	return n >= min && n <= max
}

// @ requires 0 <= lower && lower <= upper
// @ ensures bad == (upper < 1 || (exact && lower > 1))
// @ ensures !bad ==> (maybe == (lower == 0 || (exact && upper > 1)))
// @ ensures !(bad && maybe)
func cardinality(lower, upper int, exact bool) (bad, maybe bool) {
	if upper == 0 || (exact && lower >= 2) {
		return true, false
	}
	return false, lower < 1 || (exact && upper >= 2)
}

// @ requires definite ==> possible
// @ requires 0 <= lower && lower <= upper
// @ ensures bad == (lower > 0 && ((requireSubject && !possible) || (!requireSubject && definite)))
// @ ensures maybe == (!bad && upper > 0 && ((requireSubject && !definite) || (!requireSubject && possible)))
// @ ensures !(bad && maybe)
func conditionalPresence(definite, possible bool, lower, upper int, requireSubject bool) (bad, maybe bool) {
	if upper == 0 {
		return false, false
	}
	if requireSubject {
		if definite {
			return false, false
		}
		if lower > 0 && !possible {
			return true, false
		}
	} else {
		if !possible {
			return false, false
		}
		if lower > 0 && definite {
			return true, false
		}
	}
	return false, true
}
