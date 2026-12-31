package analysis

// applyLevel decides the severity of a finding under a configured rule level.
// The level is empty for a rule that is not configured.
// @ requires severity == "error" || severity == "warning" || severity == "info" || severity == "deferred"
// @ requires level == "" || level == "off" || level == "warning" || level == "error"
// @ ensures syntaxError || level == "" ==> result == severity && !hidden
// @ ensures hidden == (!syntaxError && level == "off")
// @ ensures severity == "deferred" ==> result == "deferred"
// @ ensures !syntaxError && severity != "deferred" && (level == "warning" || level == "error") ==> result == level
func applyLevel(severity, level string, syntaxError bool) (result string, hidden bool) {
	if syntaxError || level == "" {
		return severity, false
	}
	if level == "off" {
		return severity, true
	}
	if severity == "deferred" {
		return severity, false
	}
	return level, false
}
