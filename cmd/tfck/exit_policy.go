package main

// @ ensures status == 0 || status == 1 || status == 2 || status == 3
// @ ensures (status == 2) == outputFailed
// @ ensures (status == 1) == (!outputFailed && (errors || (warnings && failOnWarning)))
// @ ensures (status == 3) == (!outputFailed && !errors && (!warnings || !failOnWarning) && deferred && requireComplete)
func reportExit(outputFailed, errors, warnings, failOnWarning, deferred, requireComplete bool) (status int) {
	if outputFailed {
		return 2
	}
	if errors || failOnWarning && warnings {
		return 1
	}
	if deferred && requireComplete {
		return 3
	}
	return 0
}
