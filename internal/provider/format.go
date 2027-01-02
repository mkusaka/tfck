package provider

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/zclconf/go-cty/cty"
)

// formatted decides the formats that validators of the plugin SDK check, in the
// same way. Pattern is the name of the format.
func (c Constraint) formatted(text string) bool {
	if text == "" && c.emptyPasses {
		return true
	}
	switch c.Pattern {
	case "duration":
		_, err := time.ParseDuration(text)
		return err == nil
	case "ARN":
		return strings.HasPrefix(text, "arn:") && strings.Count(text, ":") >= 5 && (c.pattern == nil || c.pattern.MatchString(text))
	case "JSON":
		var v any
		return text == "" || json.Unmarshal([]byte(text), &v) == nil
	case "IP address":
		return net.ParseIP(text) != nil
	case "IPv4 address":
		return net.ParseIP(text).To4() != nil
	case "CIDR block":
		_, _, err := net.ParseCIDR(text)
		return err == nil
	case "RFC 3339 time":
		_, err := time.Parse(time.RFC3339, text)
		return err == nil
	case "base64":
		_, err := base64.StdEncoding.DecodeString(text)
		return text != "" && err == nil
	case "URL":
		u, err := url.Parse(text)
		return err == nil && u.Host != "" && slices.Contains(c.Values, u.Scheme)
	}
	return true
}

func (c Constraint) formatName() string {
	if c.Pattern == "URL" {
		return "URL with " + strings.Join(c.Values, " or ")
	}
	if c.Pattern == "duration" {
		return "duration such as 30m or 1h"
	}
	if c.pattern != nil {
		return c.Pattern + " matching " + Display(cty.StringVal(c.pattern.String()))
	}
	return c.Pattern
}
