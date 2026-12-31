package analysis

// expansionLosesInstances reports whether instance keys of one expansion mode
// ("", count or for_each) have no counterpart in another. Terraform itself
// moves an object between a single instance and index 0.
// @ ensures result == (from != to && (from == "for_each" || to == "for_each"))
func expansionLosesInstances(from, to string) (result bool) {
	return from != to && (from == "for_each" || to == "for_each")
}
