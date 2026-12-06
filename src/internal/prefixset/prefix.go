package prefixset

import (
	"net/netip"
	"sort"
)

func FromRaw(b []byte, fam int, bits int) (netip.Prefix, bool) {
	maxBits := 32
	addrLen := 4
	if fam == 6 {
		maxBits = 128
		addrLen = 16
	}
	if bits < 0 || bits > maxBits || len(b) < addrLen {
		return netip.Prefix{}, false
	}
	var addr netip.Addr
	if fam == 4 {
		var a [4]byte
		copy(a[:], b[:4])
		addr = netip.AddrFrom4(a)
	} else {
		var a [16]byte
		copy(a[:], b[:16])
		addr = netip.AddrFrom16(a)
	}
	return netip.PrefixFrom(addr, bits).Masked(), true
}

func Family(p netip.Prefix) int {
	if p.Addr().Is4() {
		return 4
	}
	return 6
}

func Less(a, b netip.Prefix) bool {
	af, bf := Family(a), Family(b)
	if af != bf {
		return af < bf
	}
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c < 0
	}
	return a.Bits() < b.Bits()
}

func Sort(ps []netip.Prefix) {
	sort.Slice(ps, func(i, j int) bool { return Less(ps[i], ps[j]) })
}

func Dedupe(ps []netip.Prefix) []netip.Prefix {
	if len(ps) == 0 {
		return ps
	}
	out := ps[:1]
	for _, p := range ps[1:] {
		if p != out[len(out)-1] {
			out = append(out, p)
		}
	}
	return out
}

func Lines(ps []netip.Prefix) []byte {
	buf := make([]byte, 0, len(ps)*24)
	for _, p := range ps {
		buf = append(buf, p.String()...)
		buf = append(buf, '\n')
	}
	return buf
}

func ParseAll(lines []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(lines))
	for _, line := range lines {
		p, err := netip.ParsePrefix(line)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}
