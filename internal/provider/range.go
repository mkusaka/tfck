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

// @ requires always ==> possible
// @ requires 0 <= low && low <= high
// @ ensures bad == (low > 0 && ((requireSubject && !possible) || (!requireSubject && always)))
// @ ensures maybe == (!bad && high > 0 && ((requireSubject && !always) || (!requireSubject && possible)))
// @ ensures !(bad && maybe)
func conditionalPresence(always, possible bool, low, high int, requireSubject bool) (bad, maybe bool) {
	if high == 0 {
		return false, false
	}
	if requireSubject {
		if always {
			return false, false
		}
		if low > 0 && !possible {
			return true, false
		}
	} else {
		if !possible {
			return false, false
		}
		if low > 0 && always {
			return true, false
		}
	}
	return false, true
}
