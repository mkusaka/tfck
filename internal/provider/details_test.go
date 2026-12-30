package provider

import (
	"strings"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

func TestDisplay(t *testing.T) {
	for _, tc := range []struct {
		v    cty.Value
		want string
	}{
		{cty.NumberIntVal(1200), "1200"},
		{cty.NumberFloatVal(1.5), "1.5"},
		{cty.StringVal("a\nb"), `"a\nb"`},
		{cty.True, "true"},
		{cty.NullVal(cty.String), "null"},
		{cty.UnknownVal(cty.String), ""},
		{cty.StringVal("hidden").Mark("sensitive"), ""},
		{cty.NullVal(cty.String).Mark("sensitive"), ""},
		{cty.ListVal([]cty.Value{cty.StringVal("hidden").Mark("sensitive")}), ""},
		{cty.NilVal, ""},
	} {
		if got := Display(tc.v); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
	if got := Display(cty.StringVal(strings.Repeat("é", 500))); len([]rune(got)) > displayLimit+5 {
		t.Fatal("value was not truncated")
	}
}
