package main

// showFinding decides whether --level prints a finding. Errors always show,
// and a lower level shows everything that a higher one does.
// @ requires level == "info" || level == "warn" || level == "error"
// @ requires severity == "error" || severity == "warning" || severity == "deferred" || severity == "info"
// @ ensures severity == "error" ==> show
// @ ensures level == "info" ==> show
// @ ensures level == "error" ==> show == (severity == "error")
// @ ensures level == "warn" ==> show == (severity != "info")
func showFinding(severity, level string) (show bool) {
	if severity == "info" {
		return level == "info"
	}
	return level != "error" || severity == "error"
}
