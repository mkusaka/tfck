package analysis

const (
	minInt64 = -1 << 63
	maxInt64 = 1<<63 - 1
)

// tightenBounds intersects an int64 interval with a comparison. The set flags
// track endpoint provenance, including ties. ok is false when the strict
// endpoint would fall outside int64; the returned interval is then empty.
// @ requires (less && !more && !equal) || (!less && more && !equal) || (!less && !more && equal)
// @ requires strict ==> !equal
// @ requires minInt64 <= lower && lower <= maxInt64 && minInt64 <= upper && upper <= maxInt64 && minInt64 <= n && n <= maxInt64
// @ ensures newLower >= lower && newUpper <= upper
// @ ensures forall x int64 :: (minInt64 <= x && x <= maxInt64) ==> ((newLower <= x && x <= newUpper) == (lower <= x && x <= upper && (!less || x <= n) && (!more || x >= n) && (!equal || x == n) && (!strict || x != n)))
// @ ensures ok == !(strict && ((less && n == minInt64) || (more && n == maxInt64)))
// @ ensures !ok ==> (newLower == maxInt64 && newUpper == minInt64 && !setLower && !setUpper)
// @ ensures ok ==> (setLower == ((more || equal) && ((!strict && n >= lower) || (strict && n + 1 >= lower))))
// @ ensures ok ==> (setUpper == ((less || equal) && ((!strict && n <= upper) || (strict && n - 1 <= upper))))
// @ ensures ok ==> (newLower == (setLower ? (strict ? n + 1 : n) : lower))
// @ ensures ok ==> (newUpper == (setUpper ? (strict ? n - 1 : n) : upper))
func tightenBounds(lower, upper, n int64, less, more, equal, strict bool) (newLower, newUpper int64, setLower, setUpper, ok bool) {
	if strict && less {
		if n == minInt64 {
			return maxInt64, minInt64, false, false, false
		}
		n--
	}
	if strict && more {
		if n == maxInt64 {
			return maxInt64, minInt64, false, false, false
		}
		n++
	}
	setLower = (more || equal) && n >= lower
	setUpper = (less || equal) && n <= upper
	if setLower {
		lower = n
	}
	if setUpper {
		upper = n
	}
	return lower, upper, setLower, setUpper, true
}

// integerRangeWitness uses only explicit endpoints, checking the upper first.
// @ requires lower <= upper && minimum <= maximum
// @ ensures found == ((upperKnown && upper > maximum) || (lowerKnown && lower < minimum))
// @ ensures fromUpper == (upperKnown && upper > maximum)
// @ ensures fromUpper ==> witness == upper
// @ ensures found && !fromUpper ==> witness == lower
// @ ensures found ==> (lower <= witness && witness <= upper && (witness < minimum || witness > maximum))
// @ ensures !found ==> (witness == 0 && ((lowerKnown && upperKnown) ==> (minimum <= lower && upper <= maximum)))
func integerRangeWitness(lower, upper, minimum, maximum int64, lowerKnown, upperKnown bool) (witness int64, fromUpper, found bool) {
	if upperKnown && upper > maximum {
		return upper, true, true
	}
	if lowerKnown && lower < minimum {
		return lower, false, true
	}
	return 0, false, false
}
