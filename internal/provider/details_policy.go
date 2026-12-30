package provider

// RPC details can echo any input, not just the attribute named in the error.
// @ ensures allowed == !(markedInput || markedConfig)
func rpcDetailsAllowed(markedInput, markedConfig bool) (allowed bool) {
	return !markedInput && !markedConfig
}
