package analysis

type expansionDependency int

const (
	expansionPlan expansionDependency = iota
	expansionApply
	expansionUnknown // Ambiguity takes precedence over an apply dependency.
)

// Dependency and validity are independent checks.
// @ requires expansionPlan <= dep && dep <= expansionUnknown
// @ ensures warn == (dep == expansionApply)
// @ ensures deferred == (dep == expansionUnknown || !proven)
// @ ensures (!warn && !deferred) == (dep == expansionPlan && proven)
func countExpansionDecision(dep expansionDependency, proven bool) (warn, deferred bool) {
	return dep == expansionApply, dep == expansionUnknown || !proven
}

// @ requires expansionPlan <= dep && dep <= expansionUnknown
// @ ensures warn == (dep == expansionApply)
// @ ensures deferred == (dep == expansionUnknown || (!mapOrObject && !stringSet))
// @ ensures (!warn && !deferred) == (dep == expansionPlan && (mapOrObject || stringSet))
func keysExpansionDecision(dep expansionDependency, mapOrObject, stringSet bool) (warn, deferred bool) {
	return countExpansionDecision(dep, mapOrObject || stringSet)
}
