package lsp

// @ requires size >= 0
// @ ensures 0 <= start && start <= end && end <= size
// @ ensures a <= 0 ==> start == 0
// @ ensures a >= size ==> start == size
// @ ensures 0 <= a && a <= size ==> start == a
// @ ensures b <= start ==> end == start
// @ ensures b >= size ==> end == size
// @ ensures start <= b && b <= size ==> end == b
func clampByteRange(a, b, size int) (start, end int) {
	start = a
	if start < 0 {
		start = 0
	} else if start > size {
		start = size
	}
	end = b
	if end < start {
		end = start
	} else if end > size {
		end = size
	}
	return
}

// @ requires 0 < remaining && (width == 1 || width == 2)
// @ ensures exact == (width <= remaining)
// @ ensures exact ==> (0 <= next && next < remaining && next + width == remaining)
// @ ensures !exact ==> (remaining == 1 && width == 2 && next == 0)
func consumeColumn(remaining, width int) (next int, exact bool) {
	if remaining < width {
		return 0, false
	}
	return remaining - width, true
}
