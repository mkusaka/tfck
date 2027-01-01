package provider

import "testing"

func TestFormats(t *testing.T) {
	for name, tc := range map[string]struct{ good, bad []string }{
		"JSON":          {[]string{"", "{}", "1", `"a"`, "[1]"}, []string{"{", "a", "{} {}", " "}},
		"IP address":    {[]string{"10.0.0.1", "::1"}, []string{"", "10.0.0.285", "10.0.0.0/8", "a"}},
		"IPv4 address":  {[]string{"10.0.0.1", "::ffff:10.0.0.1"}, []string{"", "::1", "a"}},
		"CIDR block":    {[]string{"10.0.0.1/8", "::/0"}, []string{"", "10.0.0.1", "10.0.0.0/33"}},
		"RFC 3339 time": {[]string{"2027-01-01T00:00:00Z", "2027-01-01T00:00:00+09:00"}, []string{"", "2027-01-01", "2027-13-01T00:00:00Z"}},
		"base64":        {[]string{"YQ=="}, []string{"", "a"}},
		"URL":           {[]string{"https://a.example/b"}, []string{"", "a.example", "http://a.example", "https://"}},
	} {
		c := Constraint{Kind: "format", Pattern: name, Values: []string{"https"}}
		for _, text := range tc.good {
			if !c.formatted(text) {
				t.Errorf("%s: %q is valid", name, text)
			}
		}
		for _, text := range tc.bad {
			if c.formatted(text) {
				t.Errorf("%s: %q is invalid", name, text)
			}
		}
	}
}
