package builtin

import (
	"math/big"
	"net"
	"net/netip"
	"strings"

	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

func network(m map[string]fn) {
	m["cidrhost"] = fixed(str, func(a []value) (value, error) { return cidr(a, "host") }, str, num)
	m["cidrsubnet"] = fixed(str, func(a []value) (value, error) { return cidr(a, "subnet") }, str, num, num)
	m["cidrnetmask"] = fixed(str, func(a []value) (value, error) {
		p, e := parsePrefix(a[0].AsString())
		if e != nil || !p.Masked().Addr().Unmap().Is4() {
			return cty.NilVal, invalid
		}
		return cty.StringVal(net.IP(net.CIDRMask(p.Bits(), p.Addr().BitLen())).String()), nil
	}, str)
	m["cidrsubnets"] = function.New(&function.Spec{Params: []param{arg(str)}, VarParam: new(arg(num)), Type: function.StaticReturnType(cty.List(str)), Impl: func(a []value, _ typ) (value, error) { return cidr(a, "subnets") }})
}
func cidr(a []value, kind string) (value, error) {
	p, e := parsePrefix(a[0].AsString())
	if e != nil {
		return cty.NilVal, invalid
	}
	width := p.Addr().BitLen()
	offset := new(big.Int)
	remaining := width - p.Bits()
	limit := new(big.Int).Lsh(big.NewInt(1), uint(remaining))
	var out []value
	if zero := p.Masked().Addr().Unmap(); kind == "subnets" && len(a) > 1 && zero.IsUnspecified() {
		return cty.NilVal, invalid // Terraform looks for the network before the first one.
	}
	if kind == "host" {
		n, acc := a[1].AsBigFloat().Int(nil)
		if acc != big.Exact {
			return cty.NilVal, invalid
		}
		if n.Sign() < 0 {
			n.Add(n, limit)
		}
		if n.Sign() < 0 || n.Cmp(limit) >= 0 {
			return cty.NilVal, invalid
		}
		// Terraform 1.15 addresses the high 32 bits of mapped networks
		// when applying a host number. A zero offset renders as IPv4.
		if p.Masked().Addr().Is4In6() {
			n.Lsh(n, 96)
		}
		return cty.StringVal(address(p, n).Unmap().String()), nil
	}
	for _, v := range a[1:] {
		bits, acc := v.AsBigFloat().Int64()
		if kind == "subnet" && acc == big.Exact && bits < 0 {
			return cty.UnknownVal(str), nil // Terraform accepts it and returns a larger network.
		}
		if acc != big.Exact || bits < 0 || bits > int64(remaining) {
			return cty.NilVal, invalid
		}
		shift := uint(remaining - int(bits))
		if kind == "subnet" {
			n, acc := a[2].AsBigFloat().Int(nil)
			if acc != big.Exact || n.BitLen() > int(bits) {
				return cty.NilVal, invalid
			}
			offset.Lsh(n, shift)
		} else {
			if bits == 0 || bits > 32 || p.Masked().Addr().Is4In6() {
				return cty.NilVal, invalid
			}
			// Align the next subnet to its boundary.
			offset.Add(offset, new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), shift), big.NewInt(1)))
			offset.Lsh(offset.Rsh(offset, shift), shift)
		}
		if offset.Cmp(limit) >= 0 {
			return cty.NilVal, invalid
		}
		ip, length := address(p, offset), p.Bits()+int(bits)
		if ip.Is4In6() && length >= 96 {
			ip, length = ip.Unmap(), length-96
		}
		result := cty.StringVal(netip.PrefixFrom(ip, length).String())
		if kind == "subnet" {
			return result, nil
		}
		out = append(out, result)
		offset.Add(offset, new(big.Int).Lsh(big.NewInt(1), shift))
	}
	if len(out) == 0 {
		return cty.ListValEmpty(str), nil
	}
	return cty.ListVal(out), nil
}
func address(p netip.Prefix, offset *big.Int) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	if offset.Sign() < 0 {
		// Terraform 1.15 accepts negative subnet indices within the bit
		// limit and emits the magnitude of the offset without the base.
		offset.FillBytes(b)
	} else {
		n := new(big.Int).SetBytes(b)
		n.Add(n, offset).FillBytes(b)
	}
	ip, _ := netip.AddrFromSlice(b)
	return ip
}

// Terraform treats zero-padded IPv4 octets and prefix lengths as decimal, and
// accepts more than four digits in a group of IPv6 if the first are zeros.
// Keep the common path allocation-free and leave syntax and bounds to netip.
func parsePrefix(raw string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(raw)
	if err == nil {
		return p, nil
	}
	address, bits, ok := strings.Cut(raw, "/")
	if !ok {
		return p, err
	}
	if strings.Contains(address, ".") {
		start := strings.LastIndexByte(address, ':') + 1
		parts := strings.SplitN(address[start:], ".", 5)
		if len(parts) != 4 {
			return p, err
		}
		for i := range parts {
			parts[i] = withoutZeros(parts[i])
		}
		address = address[:start] + strings.Join(parts, ".")
	}
	groups := strings.Split(address, ":") // Of IPv6, where the last can be an IPv4 address.
	for i, group := range groups {
		if !strings.Contains(group, ".") {
			groups[i] = withoutZeros(group)
		}
	}
	address = strings.Join(groups, ":")
	return netip.ParsePrefix(address + "/" + withoutZeros(bits))
}

func withoutZeros(s string) string {
	for len(s) > 1 && s[0] == '0' {
		s = s[1:]
	}
	return s
}
