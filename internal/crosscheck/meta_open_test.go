package crosscheck

// Keys identify one minimized workspace, rewrite and delta. Remove the entries
// for a bug when it is fixed; other mismatches at the same site still fail.
var metaOpen = map[string]struct{}{
	// Not a bug: once the misspelled name is right, the fallback is redundant.
	"fix/new:TFCK_TRY/be1854fc9284a6ba3987493b51b4b81868c735139f72a1133888b84ba13067c5":        {},
	"unsafe-fix/new:TFCK_TRY/be1854fc9284a6ba3987493b51b4b81868c735139f72a1133888b84ba13067c5": {},
}
