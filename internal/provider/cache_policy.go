package provider

const schemaCacheFormat = 1

// @ ensures matches == (lockedAddress == address && lockedVersion == version && lockedHash == hash && format == schemaCacheFormat)
func cacheEntryMatches(lockedAddress, lockedVersion, lockedHash, address, version, hash string, format int) (matches bool) {
	return lockedAddress == address && lockedVersion == version && lockedHash == hash && format == schemaCacheFormat
}
