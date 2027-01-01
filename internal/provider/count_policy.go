package provider

// blockCounts bounds the number of blocks that the provider sees: between lower
// and upper real ones, and between minMore and maxMore that are not known. If
// equal blocks collapse, as in a set, more of them need not raise the number.
// over tells that most is no bound.
// @ ensures !collapses && integer(lower)+integer(minMore) <= 18446744073709551615 ==> integer(least) == integer(lower)+integer(minMore)
// @ ensures !collapses && integer(lower)+integer(minMore) > 18446744073709551615 ==> least == 18446744073709551615
// @ ensures collapses ==> least == (lower == 0 && minMore > 0 ? 1 : lower)
// @ ensures over == (integer(upper)+integer(maxMore) > 18446744073709551615)
// @ ensures !over ==> integer(most) == integer(upper)+integer(maxMore)
// @ ensures over ==> most == 18446744073709551615
func blockCounts(lower, upper, minMore, maxMore uint64, collapses bool) (least, most uint64, over bool) {
	least, most = lower, upper
	if collapses {
		if least == 0 && minMore > 0 {
			least = 1
		}
	} else if minMore > 18446744073709551615-least {
		least = 18446744073709551615
	} else {
		least += minMore
	}
	if maxMore > 18446744073709551615-most {
		return least, 18446744073709551615, true
	}
	return least, most + maxMore, false
}
