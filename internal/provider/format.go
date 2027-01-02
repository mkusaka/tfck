package provider

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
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
		d, err := time.ParseDuration(text)
		return err == nil && (c.Min == 0 && c.Max == 0 || inRange(int64(d), c.Min, c.Max))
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
	case "CIDR network":
		ip, network, err := net.ParseCIDR(text)
		if err != nil || !ip.Equal(network.IP) {
			return false
		}
		bits, _ := network.Mask.Size()
		return c.Max == 0 || inRange(int64(bits), c.Min, c.Max)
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
	if c.Pattern == "CIDR network" {
		if c.Max > 0 {
			return fmt.Sprintf("CIDR block of a whole network with a prefix from %d to %d, such as 10.0.0.0/%d", c.Min, c.Max, c.Min)
		}
		return "CIDR block of a whole network, such as 10.0.0.0/16"
	}
	if c.Pattern == "duration" {
		switch {
		case c.Min == 0 && c.Max == 0:
			return "duration such as 30m or 1h"
		case c.Min == math.MinInt64:
			return "duration of at most " + time.Duration(c.Max).String()
		case c.Max == math.MaxInt64:
			return "duration of at least " + time.Duration(c.Min).String()
		default:
			return fmt.Sprintf("duration from %s to %s", time.Duration(c.Min), time.Duration(c.Max))
		}
	}
	if c.pattern != nil {
		return c.Pattern + " matching " + Display(cty.StringVal(c.pattern.String()))
	}
	return c.Pattern
}
