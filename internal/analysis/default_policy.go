package analysis

// @ ensures !hasDefault ==> !result
// @ ensures !supplied ==> (result == hasDefault)
// @ ensures supplied && !isNull ==> !result
// @ ensures supplied && isNull ==> (result == (hasDefault && !nullable))
func useDefault(supplied, isNull, nullable, hasDefault bool) (result bool) {
	return hasDefault && (!supplied || (isNull && !nullable))
}
