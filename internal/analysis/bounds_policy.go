package analysis

// A length lies between lower and upper. An upper bound equal to the limit
// means that no bound is known.

// addLengths adds two lengths and stops at the limit.
// @ requires 0 <= a && a <= limit && 0 <= b && b <= limit && limit <= 9223372036854775807
// @ ensures integer(a) + integer(b) <= integer(limit) ==> integer(sum) == integer(a) + integer(b)
// @ ensures integer(a) + integer(b) > integer(limit) ==> sum == limit
// @ ensures a <= sum && b <= sum && sum <= limit
func addLengths(a, b, limit int64) (sum int64) {
	if b > limit-a {
		return limit
	}
	// @ assert integer(a) + integer(b) <= integer(limit)
	return a + b
}

// eitherBounds covers a length that satisfies one of two ranges.
// @ ensures forall n int :: {eitherWitness(n)} (aLower <= n && n <= aUpper) || (bLower <= n && n <= bUpper) ==> lower <= n && n <= upper
// @ ensures (lower == aLower || lower == bLower) && (upper == aUpper || upper == bUpper)
// @ ensures lower <= aLower && lower <= bLower && upper >= aUpper && upper >= bUpper
func eitherBounds(aLower, aUpper, bLower, bUpper int) (lower, upper int) {
	lower, upper = aLower, aUpper
	if bLower < lower {
		lower = bLower
	}
	if bUpper > upper {
		upper = bUpper
	}
	return
}

// @ ghost
// @ decreases
// @ pure func eitherWitness(n int) bool { return true }

// distinctLower is the least number of distinct elements in a collection with
// at least lower elements: removing duplicates never empties it.
// @ requires 0 <= lower
// @ ensures forall n, distinct int :: {distinctCount(n, distinct)} lower <= n && distinctCount(n, distinct) ==> result <= distinct
// @ ensures distinctCount(lower, result)
func distinctLower(lower int) (result int) {
	if lower > 0 {
		result = 1
	}
	// @ assert distinctCount(lower, result)
	return
}

// @ ghost
// @ decreases
// @ pure func distinctCount(n, distinct int) bool { return 0 <= distinct && distinct <= n && (n > 0 ==> distinct > 0) }

// meetBounds combines two correct ranges of the same length. Contradictory
// ranges mean that one description is unusable, and the first one is kept.
// @ requires aLower <= aUpper
// @ ensures lower <= upper && aLower <= lower && upper <= aUpper
// @ ensures forall n int :: {eitherWitness(n)} aLower <= n && n <= aUpper && bLower <= n && n <= bUpper ==> lower <= n && n <= upper
// @ ensures (lower == aLower && upper == aUpper) || (lower >= bLower && upper <= bUpper)
func meetBounds(aLower, aUpper, bLower, bUpper int) (lower, upper int) {
	lower, upper = aLower, aUpper
	if bLower > lower {
		lower = bLower
	}
	if bUpper < upper {
		upper = bUpper
	}
	if lower > upper {
		return aLower, aUpper
	}
	return
}
