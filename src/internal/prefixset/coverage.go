package prefixset

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"sort"
)

type U128 struct {
	Hi, Lo uint64
}

func (x U128) Cmp(y U128) int {
	switch {
	case x.Hi < y.Hi:
		return -1
	case x.Hi > y.Hi:
		return 1
	case x.Lo < y.Lo:
		return -1
	case x.Lo > y.Lo:
		return 1
	}
	return 0
}

func (x U128) Next() U128 {
	if x.Lo == ^uint64(0) {
		return U128{Hi: x.Hi + 1, Lo: 0}
	}
	return U128{Hi: x.Hi, Lo: x.Lo + 1}
}

func (x U128) Add(y U128) U128 {
	lo := x.Lo + y.Lo
	hi := x.Hi + y.Hi
	if lo < x.Lo {
		hi++
	}
	return U128{Hi: hi, Lo: lo}
}

func (x U128) Sub(y U128) U128 {
	hi, lo := x.Hi-y.Hi, x.Lo-y.Lo
	if x.Lo < y.Lo {
		hi--
	}
	return U128{Hi: hi, Lo: lo}
}

func (x U128) String() string {
	if x.Hi == 0 {
		return fmt.Sprintf("%d", x.Lo)
	}
	return fmt.Sprintf("0x%016x%016x", x.Hi, x.Lo)
}

func addrValue(a netip.Addr) U128 {
	if a.Is4() {
		v := a.As4()
		return U128{Lo: uint64(binary.BigEndian.Uint32(v[:]))}
	}
	v := a.As16()
	return U128{Hi: binary.BigEndian.Uint64(v[:8]), Lo: binary.BigEndian.Uint64(v[8:])}
}

func Range(p netip.Prefix) (U128, U128) {
	start := addrValue(p.Addr())
	width := 32
	if p.Addr().Is6() {
		width = 128
	}
	host := width - p.Bits()
	if host <= 0 {
		return start, start
	}
	end := start
	if host >= 64 {
		end.Lo = ^uint64(0)
		rem := host - 64
		if rem >= 64 {
			end.Hi = ^uint64(0)
		} else if rem > 0 {
			end.Hi |= (uint64(1) << uint(rem)) - 1
		}
	} else {
		end.Lo |= (uint64(1) << uint(host)) - 1
	}
	return start, end
}

func MergedCoverage(ps []netip.Prefix) U128 {
	type rng struct{ s, e U128 }
	rs := make([]rng, 0, len(ps))
	for _, p := range ps {
		s, e := Range(p)
		rs = append(rs, rng{s, e})
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].s.Cmp(rs[j].s) < 0 })
	var total U128
	for i := 0; i < len(rs); {
		s, e := rs[i].s, rs[i].e
		j := i + 1
		for j < len(rs) && rs[j].s.Cmp(e.Next()) <= 0 {
			if rs[j].e.Cmp(e) > 0 {
				e = rs[j].e
			}
			j++
		}
		total = total.Add(e.Sub(s).Next())
		i = j
	}
	return total
}

func RedundantAggregates(all, big []netip.Prefix) map[netip.Prefix]struct{} {
	out := make(map[netip.Prefix]struct{})
	if len(big) == 0 {
		return out
	}
	type rng struct {
		p     netip.Prefix
		start U128
		end   U128
	}
	ranges := make([]rng, 0, len(all))
	for _, p := range all {
		s, e := Range(p)
		ranges = append(ranges, rng{p: p, start: s, end: e})
	}
	sort.Slice(ranges, func(i, j int) bool {
		if c := ranges[i].start.Cmp(ranges[j].start); c != 0 {
			return c < 0
		}
		return ranges[i].end.Cmp(ranges[j].end) < 0
	})
	for _, b := range big {
		bs, be := Range(b)
		lo := sort.Search(len(ranges), func(i int) bool { return ranges[i].start.Cmp(bs) >= 0 })
		expected := bs
		covered := true
		for i := lo; i < len(ranges); i++ {
			r := ranges[i]
			if r.start.Cmp(be) > 0 {
				break
			}
			if r.p == b || r.p.Bits() <= b.Bits() {
				continue
			}
			if r.end.Cmp(expected) < 0 {
				continue
			}
			if r.start.Cmp(expected) > 0 {
				covered = false
				break
			}
			expected = r.end.Next()
			if expected.Cmp(be) > 0 {
				break
			}
		}
		if covered && expected.Cmp(be) > 0 {
			out[b] = struct{}{}
		}
	}
	return out
}

func containedInAny(p netip.Prefix, parents map[netip.Prefix]struct{}) bool {
	if len(parents) == 0 {
		return false
	}
	for k := p.Bits() - 1; k >= 0; k-- {
		if _, ok := parents[netip.PrefixFrom(p.Addr(), k).Masked()]; ok {
			return true
		}
	}
	return false
}

func BuildTables(ps []netip.Prefix, maxLen int) (vague, precise []netip.Prefix, redundant int, patched int) {
	var big, small []netip.Prefix
	for _, p := range ps {
		if int(p.Bits()) <= maxLen {
			big = append(big, p)
		} else {
			small = append(small, p)
		}
	}
	bigSet := make(map[netip.Prefix]struct{}, len(big))
	for _, b := range big {
		bigSet[b] = struct{}{}
	}
	redundantSet := RedundantAggregates(ps, big)

	vague = append(vague, big...)
	for _, p := range small {
		if !containedInAny(p, bigSet) {
			vague = append(vague, p)
			patched++
		}
	}
	precise = make([]netip.Prefix, 0, len(ps))
	for _, p := range ps {
		if _, drop := redundantSet[p]; drop {
			redundant++
			continue
		}
		precise = append(precise, p)
	}
	Sort(vague)
	vague = Dedupe(vague)
	Sort(precise)
	precise = Dedupe(precise)
	return vague, precise, redundant, patched
}
