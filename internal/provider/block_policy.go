package provider

// @ ghost
// @ decreases 0
// @ pure func possibleBlockCount(n integer, lower, upper uint64, unknownCount bool) bool {
// @     return integer(lower) <= n && (unknownCount || n <= integer(upper))
// @ }

// @ ghost
// @ decreases 0
// @ pure func allowedBlockCount(n integer, minItems, maxItems uint64) bool {
// @     return integer(minItems) <= n && (maxItems == 0 || n <= integer(maxItems))
// @ }

// blockCardinality treats an unknown upper bound as unbounded, even when a
// finite schema limit is the largest uint64. A zero maximum means no limit.
// @ requires unknownCount || lower <= upper
// @ ensures fail == !(exists n integer :: {possibleBlockCount(n, lower, upper, unknownCount)} possibleBlockCount(n, lower, upper, unknownCount) && allowedBlockCount(n, minItems, maxItems))
// @ ensures (!fail && !deferCheck) == (forall n integer :: {possibleBlockCount(n, lower, upper, unknownCount)} possibleBlockCount(n, lower, upper, unknownCount) ==> allowedBlockCount(n, minItems, maxItems))
// @ ensures deferCheck == ((exists n integer :: {possibleBlockCount(n, lower, upper, unknownCount)} possibleBlockCount(n, lower, upper, unknownCount) && allowedBlockCount(n, minItems, maxItems)) && (exists n integer :: {possibleBlockCount(n, lower, upper, unknownCount)} possibleBlockCount(n, lower, upper, unknownCount) && !allowedBlockCount(n, minItems, maxItems)))
// @ ensures !(fail && deferCheck)
func blockCardinality(lower, upper, minItems, maxItems uint64, unknownCount bool) (fail, deferCheck bool) {
	if maxItems != 0 && (minItems > maxItems || lower > maxItems) || !unknownCount && upper < minItems {
		// @ assert possibleBlockCount(integer(lower), lower, upper, unknownCount) && !allowedBlockCount(integer(lower), minItems, maxItems)
		return true, false
	}
	// @ ghost var valid integer = integer(lower)
	// @ if lower < minItems { valid = integer(minItems) }
	// @ assert possibleBlockCount(valid, lower, upper, unknownCount) && allowedBlockCount(valid, minItems, maxItems)
	deferCheck = lower < minItems || maxItems != 0 && (unknownCount || upper > maxItems)
	// @ if deferCheck {
	// @     ghost var invalid integer = integer(lower)
	// @     if lower >= minItems { invalid = integer(maxItems) + 1 }
	// @     assert possibleBlockCount(invalid, lower, upper, unknownCount) && !allowedBlockCount(invalid, minItems, maxItems)
	// @ }
	return false, deferCheck
}
