package provider

const (
	noPackageHash     = "lockfile has no h1 package hash"
	unreadablePackage = "cannot verify installed package"
)

// @ ensures (reason == "") == (hasH1 && matches && unique && readable)
// @ ensures !hasH1 ==> reason == noPackageHash
// @ ensures hasH1 && !readable ==> reason == unreadablePackage
// @ ensures hasH1 && readable && !matches ==> reason == "installed package does not match any locked h1 hash"
// @ ensures hasH1 && readable && matches && !unique ==> reason == "installed package does not contain exactly one matching executable"
func providerPackageFailure(hasH1, matches, unique, readable bool) (reason string) {
	if !hasH1 {
		return noPackageHash
	}
	if !readable {
		return unreadablePackage
	}
	if !matches {
		return "installed package does not match any locked h1 hash"
	}
	if !unique {
		return "installed package does not contain exactly one matching executable"
	}
	return ""
}
