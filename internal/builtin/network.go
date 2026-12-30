package builtin

import (
	"math/big"
	"net"
	"net/netip"

	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

func network(m map[string]fn) {
	m["cidrhost"] = fixed(str, func(a []value) (value, error) { return cidr(a, "host") }, str, num)
	m["cidrsubnet"] = fixed(str, func(a []value) (value, error) { return cidr(a, "subnet") }, str, num, num)
	m["cidrnetmask"] = fixed(str, func(a []value) (value, error) {
		p, e := netip.ParsePrefix(a[0].AsString())
		if e != nil || !p.Addr().Is4() {
			return cty.NilVal, invalid
		}
		return cty.StringVal(net.IP(net.CIDRMask(p.Bits(), 32)).String()), nil
	}, str)
	m["cidrsubnets"] = function.New(&function.Spec{Params: []param{arg(str)}, VarParam: ptr(arg(num)), Type: function.StaticReturnType(cty.List(str)), Impl: func(a []value, _ typ) (value, error) { return cidr(a, "subnets") }})
}
func cidr(a []value, kind string) (value, error) {
	p, e := netip.ParsePrefix(a[0].AsString())
	if e != nil {
		return cty.NilVal, invalid
	}
	width := p.Addr().BitLen()
	offset := new(big.Int)
	remaining := width - p.Bits()
	limit := new(big.Int).Lsh(big.NewInt(1), uint(remaining))
	var out []value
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
		return cty.StringVal(address(p, n).String()), nil
	}
	for _, v := range a[1:] {
		bits, acc := v.AsBigFloat().Int64()
		if acc != big.Exact || bits < 0 || bits > int64(remaining) {
			return cty.NilVal, invalid
		}
		shift := uint(remaining - int(bits))
		if kind == "subnet" {
			n, acc := a[2].AsBigFloat().Int(nil)
			if acc != big.Exact || n.Sign() < 0 || n.BitLen() > int(bits) {
				return cty.NilVal, invalid
			}
			offset.Lsh(n, shift)
		} else {
			if bits == 0 || bits > 32 {
				return cty.NilVal, invalid
			}
			// Align the next subnet to its boundary.
			offset.Add(offset, new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), shift), big.NewInt(1)))
			offset.Lsh(offset.Rsh(offset, shift), shift)
		}
		if offset.Cmp(limit) >= 0 {
			return cty.NilVal, invalid
		}
		result := cty.StringVal(netip.PrefixFrom(address(p, offset), p.Bits()+int(bits)).String())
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
	n := new(big.Int).SetBytes(b)
	n.Add(n, offset).FillBytes(b)
	ip, _ := netip.AddrFromSlice(b)
	return ip
}
