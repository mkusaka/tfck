package analysis

// formatVerbs counts the values that a format consumes in order. A width or
// an index taken from the values is not supported. Each verb needs a percent
// sign and a letter of its own, which bounds the count.
// @ requires acc(text, 1/2) && len(text) <= 2147483646
// @ ensures acc(text, 1/2)
// @ ensures 0 <= count && 2 * count <= len(text)
// @ ensures !ok ==> count == 0
// @ ensures len(text) < 2 ==> count == 0
func formatVerbs(text []byte) (count int, ok bool) {
	verb := false
	// @ invariant acc(text, 1/2)
	// @ invariant 0 <= i && i <= len(text)
	// @ invariant 0 <= count
	// @ invariant !verb ==> 2 * count <= i
	// @ invariant verb ==> 2 * count + 1 <= i
	for i := 0; i < len(text); i++ {
		c := text[i]
		if !verb {
			verb = c == '%'
		} else if c == '[' || c == '*' {
			return 0, false
		} else if !formatFlag(c) {
			if c != '%' {
				count++
			}
			verb = false
		}
	}
	if verb {
		return 0, false
	}
	return count, true
}

// formatFlag reports whether a character can stand before the letter of a verb.
// @ ensures flag ==> c != '%' && c != '[' && c != '*'
func formatFlag(c byte) (flag bool) {
	return c == '+' || c == '-' || c == '#' || c == ' ' || c == '.' || c >= '0' && c <= '9'
}
