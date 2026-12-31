package analysis

// @ ensures (certainty == "unknown") == (level == "deferred")
// @ ensures (certainty == "definite") == (level != "deferred" && !conditional)
// @ ensures (certainty == "possible") == (level != "deferred" && conditional)
func findingCertainty(level string, conditional bool) (certainty string) {
	if level == "deferred" {
		return "unknown"
	}
	if conditional {
		return "possible"
	}
	return "definite"
}

// @ requires remaining >= 0
// @ ensures allowed == (remaining > 0)
// @ ensures 0 <= next && next <= remaining
// @ ensures remaining - next == 1 ==> allowed
// @ ensures allowed ==> remaining - next == 1
func expansionSlot(remaining int) (next int, allowed bool) {
	if remaining == 0 {
		return 0, false
	}
	return remaining - 1, true
}
