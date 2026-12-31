package provider

// @ ensures level != "error" ==> severity == level
// @ ensures level == "error" && (unlocated || (exact && attributeEnd)) ==> severity == "deferred"
// @ ensures level == "error" && !unlocated && (!exact || !attributeEnd) ==> severity == "error"
// @ ensures (descendant || (exact && !attributeEnd)) ==> possible
// @ ensures possible ==> (descendant || (exact && !attributeEnd))
func rpcCountFinding(level string, unlocated, exact, descendant, attributeEnd bool) (severity string, possible bool) {
	severity, possible = level, descendant
	if attributeEnd {
		unlocated = unlocated || exact
	} else if exact {
		possible = true
	}
	if level == "error" && unlocated {
		severity = "deferred"
	}
	return
}
