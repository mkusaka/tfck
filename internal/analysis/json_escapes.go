package analysis

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// JSONEscapes finds the source of a place in a template inside a JSON string.
// The parser counts from the start of the string as if it had no escapes.
type JSONEscapes struct {
	text    string
	strings [][2]int // Contents with escapes, without quotes.
}

var jsonString = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"`)

func NewJSONEscapes(text string) JSONEscapes {
	e := JSONEscapes{text: text}
	if strings.Contains(text, `\`) {
		for _, at := range jsonString.FindAllStringIndex(text, -1) {
			if strings.Contains(text[at[0]:at[1]], `\`) {
				e.strings = append(e.strings, [2]int{at[0] + 1, at[1] - 1})
			}
		}
	}
	return e
}

// Raw returns the byte offset in the file. Other offsets stay as they are.
func (e JSONEscapes) Raw(pos int) int {
	i, _ := slices.BinarySearchFunc(e.strings, pos, func(at [2]int, pos int) int { return at[1] - pos })
	if i == len(e.strings) || pos <= e.strings[i][0] {
		return pos
	}
	raw, end := e.strings[i][0], e.strings[i][1]
	for decoded := raw; decoded < pos && raw < end; {
		size := 1
		if e.text[raw] == '\\' {
			size = 2
			if e.text[raw+1] == 'u' {
				size = 6
				if raw+12 <= end && utf16.IsSurrogate(hexRune(e.text[raw+2:raw+6])) {
					size = 12
				}
			}
			var s string
			if raw+size > end || json.Unmarshal([]byte(`"`+e.text[raw:raw+size]+`"`), &s) != nil {
				return pos
			}
			decoded += len(s)
		} else {
			decoded++
		}
		raw += size
	}
	return raw
}

func hexRune(digits string) rune {
	n, _ := strconv.ParseUint(digits, 16, 16)
	return rune(n)
}
