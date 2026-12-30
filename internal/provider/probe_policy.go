package provider

// @ ensures warn == (probeRejected && !(baselineRejected || baselineIncomplete || probeIncomplete || cancelled))
func shouldWarnProbe(baselineRejected, baselineIncomplete, probeIncomplete, probeRejected, cancelled bool) (warn bool) {
	return !baselineRejected && !baselineIncomplete && !probeIncomplete && probeRejected && !cancelled
}
