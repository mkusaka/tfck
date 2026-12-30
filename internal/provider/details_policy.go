package provider

// RPC details can echo any input, not just the attribute named in the error.
func rpcDetailsAllowed(markedInput, markedConfig bool) bool {
	return !markedInput && !markedConfig
}
