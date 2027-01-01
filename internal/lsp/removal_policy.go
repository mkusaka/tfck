package lsp

// Blanks and comments are all that a deletion may take besides the code that
// was selected.

// @ decreases
// @ pure
// @ ensures blank == (c == ' ' || c == '\t' || c == '\r')
func isBlank(c byte) (blank bool) { return c == ' ' || c == '\t' || c == '\r' }

// @ requires acc(text, 1/4) && 0 <= at && at <= len(text) && len(text) <= 2147483647
// @ ensures acc(text, 1/4)
// @ ensures 0 <= start && start <= at
// @ ensures start == 0 || text[start-1] == '\n'
// @ ensures forall k int :: {&text[k]} start <= k && k < at ==> text[k] != '\n'
func lineStart(text []byte, at int) (start int) {
	start = at
	// @ invariant acc(text, 1/4)
	// @ invariant 0 <= start && start <= at && at <= len(text)
	// @ invariant forall k int :: {&text[k]} start <= k && k < at ==> text[k] != '\n'
	// @ decreases start
	for start > 0 {
		if text[start-1] == '\n' {
			return start
		}
		start--
	}
	return start
}

// @ requires acc(text, 1/4) && 0 <= at && at <= len(text) && len(text) <= 2147483647
// @ ensures acc(text, 1/4)
// @ ensures at <= end && end <= len(text)
// @ ensures end == len(text) || text[end] == '\n'
// @ ensures forall k int :: {&text[k]} at <= k && k < end ==> text[k] != '\n'
func lineEnd(text []byte, at int) (end int) {
	end = at
	// @ invariant acc(text, 1/4)
	// @ invariant 0 <= at && at <= end && end <= len(text)
	// @ invariant forall k int :: {&text[k]} at <= k && k < end ==> text[k] != '\n'
	// @ decreases len(text) - end
	for end < len(text) {
		if text[end] == '\n' {
			return end
		}
		end++
	}
	return end
}

// @ requires acc(text, 1/4) && 0 <= from && from <= to && to <= len(text) && len(text) <= 2147483647
// @ ensures acc(text, 1/4)
// @ ensures from <= at && at <= to
// @ ensures at == to || !isBlank(text[at])
// @ ensures forall k int :: {&text[k]} from <= k && k < at ==> isBlank(text[k])
func skipBlanks(text []byte, from, to int) (at int) {
	at = from
	// @ invariant acc(text, 1/4)
	// @ invariant 0 <= from && from <= at && at <= to && to <= len(text)
	// @ invariant forall k int :: {&text[k]} from <= k && k < at ==> isBlank(text[k])
	// @ decreases to - at
	for at < to {
		if !isBlank(text[at]) {
			return at
		}
		at++
	}
	return at
}

// startsComment reports whether a line comment starts at a position.
// @ requires acc(text, 1/4) && 0 <= at && at <= end && end <= len(text) && len(text) <= 2147483647
// @ ensures acc(text, 1/4)
// @ ensures comment == ((at < end && text[at] == '#') || (at+1 < end && text[at] == '/' && text[at+1] == '/'))
func startsComment(text []byte, at, end int) (comment bool) {
	if at == end {
		return false
	}
	if text[at] == '#' {
		return true
	}
	if end-at < 2 {
		return false
	}
	return text[at] == '/' && text[at+1] == '/'
}

// ownLines widens a span to the lines it stands on, without the last line
// break. If other code shares a line, the span stays as it is. What the wider
// span adds is blank, apart from a comment that starts at note.
// @ requires acc(text, 1/2) && 0 <= start && start <= end && end <= len(text) && len(text) <= 2147483647
// @ ensures acc(text, 1/2)
// @ ensures 0 <= first && first <= start && end <= note && note <= last && last <= len(text)
// @ ensures !whole ==> first == start && last == end
// @ ensures whole ==> (first == 0 || text[first-1] == '\n') && (last == len(text) || text[last] == '\n')
// @ ensures forall k int :: {&text[k]} first <= k && k < start ==> isBlank(text[k])
// @ ensures forall k int :: {&text[k]} end <= k && k < note ==> isBlank(text[k])
// @ ensures forall k int :: {&text[k]} end <= k && k < last ==> text[k] != '\n'
// @ ensures note < last ==> text[note] == '#' || text[note] == '/'
func ownLines(text []byte, start, end int) (first, note, last int, whole bool) {
	line, stop := lineStart(text, start), lineEnd(text, end)
	if skipBlanks(text, line, start) != start {
		return start, end, end, false
	}
	after := skipBlanks(text, end, stop)
	if after != stop && !startsComment(text, after, stop) {
		return start, end, end, false
	}
	return line, after, stop, true
}

// pastBlankLine skips the line at a position if nothing is on it.
// @ requires acc(text, 1/2) && 0 <= at && at <= len(text) && len(text) <= 2147483647
// @ ensures acc(text, 1/2)
// @ ensures at <= next && next <= len(text)
// @ ensures next == at || text[next-1] == '\n'
// @ ensures forall k int :: {&text[k]} at <= k && k < next-1 ==> isBlank(text[k])
func pastBlankLine(text []byte, at int) (next int) {
	stop := lineEnd(text, at)
	if stop == len(text) || skipBlanks(text, at, stop) != stop {
		return at
	}
	return stop + 1
}

// commentsAbove finds the first of the line comments directly above a line. At
// the top of a file they may be a license, and do not count.
// @ requires acc(text, 1/2) && 0 <= start && start <= len(text) && len(text) <= 2147483647
// @ requires start == 0 || text[start-1] == '\n'
// @ ensures acc(text, 1/2)
// @ ensures 0 <= first && first <= start
// @ ensures first == 0 || text[first-1] == '\n'
// @ ensures first == 0 ==> start == 0
func commentsAbove(text []byte, start int) (first int) {
	first = start
	// @ invariant acc(text, 1/2)
	// @ invariant 0 <= first && first <= start && start <= len(text) && len(text) <= 2147483647
	// @ invariant first == 0 || text[first-1] == '\n'
	// @ invariant start == 0 || text[start-1] == '\n'
	// @ decreases first
	for first > 0 {
		line := lineStart(text, first-1)
		if !startsComment(text, skipBlanks(text, line, first-1), first-1) {
			return first
		}
		first = line
	}
	return start
}
