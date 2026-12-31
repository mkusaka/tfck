package analysis

// caseFinding decides what an error found under an assumption means. An error
// in the inputs themselves voids an assumed value, since the module rejects it,
// but not the values of a variable file, which a plan really uses.
// @ ensures void == (!supplied && inputError)
// @ ensures report ==> definite && !known
// @ ensures report && !supplied ==> !inputError && !condition
// @ ensures supplied && definite && !known ==> report
// @ ensures !(void && report)
func caseFinding(supplied, inputError, condition, definite, known bool) (report, void bool) {
	if !supplied && inputError {
		return false, true
	}
	return (supplied || !condition) && definite && !known, false
}
