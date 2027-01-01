package analysis

// @ ghost
// @ decreases
// @ pure func nameByte(c byte) bool {
// @     return ('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z') || c == '_' || c == '-' || ('0' <= c && c <= '9')
// @ }

// asciiIdentifier decides the usual names without the parser. Reports print
// names that pass it, so it must not let any other character through.
// @ requires len(name) <= 1073741823
// @ ensures valid ==> ascii && len(name) > 0
// @ ensures valid ==> forall j int :: {name[j]} 0 <= j && j < len(name) ==> nameByte(name[j])
// @ ensures !ascii ==> !valid
func asciiIdentifier(name string) (valid, ascii bool) {
	// @ invariant 0 <= i && i <= len(name)
	// @ invariant forall j int :: {name[j]} 0 <= j && j < i ==> nameByte(name[j])
	// @ decreases len(name) - i
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c > 127 {
			return false, false
		}
		first := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		later := c == '-' || (c >= '0' && c <= '9')
		if !first && (i == 0 || !later) {
			return false, true
		}
	}
	return len(name) != 0, true
}
