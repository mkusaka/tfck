package provider

import (
	"strconv"
	"unicode/utf8"

	"github.com/zclconf/go-cty/cty"
)

// Details helps a reader repair a finding without another query. Every field
// is optional. Producers must leave out anything derived from a marked value.
type Details struct {
	Expected        string `json:"expected,omitempty"`
	Actual          string `json:"actual,omitempty"`
	Suggestion      string `json:"suggestion,omitempty"`
	ProviderMessage string `json:"provider_message,omitempty"`
}

const displayLimit = 120

// Display renders a known primitive for a diagnostic. It returns an empty
// string for marked, unknown and structural values.
func Display(v cty.Value) string {
	if v == cty.NilVal || v.IsMarked() || !v.IsKnown() {
		return ""
	}
	if v.IsNull() {
		return "null"
	}
	switch v.Type() {
	case cty.String:
		s := v.AsString()
		if utf8.RuneCountInString(s) > displayLimit {
			s = string([]rune(s)[:displayLimit]) + "..."
		}
		return strconv.Quote(s)
	case cty.Number:
		return v.AsBigFloat().Text('g', -1)
	case cty.Bool:
		return strconv.FormatBool(v.True())
	}
	return ""
}
