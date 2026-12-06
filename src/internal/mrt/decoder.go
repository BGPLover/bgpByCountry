package mrt

import (
	"bgpTableExtratTool/internal/prefixset"
	"encoding/binary"
	"errors"
)

const (
	TypeTableDumpV2 = 13
	TypeBGP4MP      = 16
	TypeBGP4MPET    = 17

	subPeerIndexTable               = 1
	subRIBIPv4Unicast               = 2
	subRIBIPv6Unicast               = 4
	subRIBIPv4UnicastAddPath        = 8
	subRIBIPv6UnicastAddPath        = 10
	subBGP4MPMessage                = 1
	subBGP4MPMessageAS4             = 4
	subBGP4MPMessageLocal           = 6
	subBGP4MPMessageAS4Local        = 7
	subBGP4MPMessageAddPath         = 9
	subBGP4MPMessageAS4AddPath      = 10
	subBGP4MPMessageLocalAddPath    = 11
	subBGP4MPMessageAS4LocalAddPath = 12

	maxRecordSize = 64 << 20
)

func be16(b []byte) uint16 { return binary.BigEndian.Uint16(b) }
func be32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }

type peerTable struct {
	as4 []bool
}

func parsePeerIndexTable(data []byte) (*peerTable, error) {
	if len(data) < 6 {
		return nil, errors.New("peer index table too short")
	}
	off := 4
	vlen := int(be16(data[off:]))
	off += 2
	if off+vlen+2 > len(data) {
		return nil, errors.New("peer index table view name out of range")
	}
	off += vlen
	count := int(be16(data[off:]))
	off += 2
	pt := &peerTable{as4: make([]bool, 0, count)}
	for i := 0; i < count; i++ {
		if off+5 > len(data) {
			return nil, errors.New("peer index table entry truncated")
		}
		peerType := data[off]
		off += 5
		if peerType&0x01 != 0 {
			off += 16
		} else {
			off += 4
		}
		if peerType&0x02 != 0 {
			off += 4
			pt.as4 = append(pt.as4, true)
		} else {
			off += 2
			pt.as4 = append(pt.as4, false)
		}
		if off > len(data) {
			return nil, errors.New("peer index table entry out of range")
		}
	}
	return pt, nil
}

type job struct {
	typ    uint16
	sub    uint16
	data   []byte
	peers  *peerTable
	source string
	srcIdx int
}

func (x *Extractor) handleJob(j job) {
	defer func() {
		if r := recover(); r != nil {
			x.stats.parseErrs.Add(1)
			x.debugf("recovered from malformed record (type=%d sub=%d source=%s): %v", j.typ, j.sub, j.source, r)
		}
	}()
	switch j.typ {
	case TypeTableDumpV2:
		x.handleRIB(j)
	case TypeBGP4MP:
		x.handleUpdateMessage(j.data, j.sub, j.srcIdx)
	case TypeBGP4MPET:
		if len(j.data) < 4 {
			return
		}
		x.handleUpdateMessage(j.data[4:], j.sub, j.srcIdx)
	}
}

func (x *Extractor) handleRIB(j job) {
	fam := 4
	addpath := false
	switch j.sub {
	case subRIBIPv4Unicast:
	case subRIBIPv6Unicast:
		fam = 6
	case subRIBIPv4UnicastAddPath:
		addpath = true
	case subRIBIPv6UnicastAddPath:
		fam = 6
		addpath = true
	default:
		return
	}
	data := j.data
	if len(data) < 7 {
		return
	}
	off := 4
	plen := int(data[off])
	off++
	maxBits := 32
	addrLen := 4
	if fam == 6 {
		maxBits = 128
		addrLen = 16
	}
	if plen < 0 || plen > maxBits {
		return
	}
	nbytes := (plen + 7) / 8
	if off+nbytes+2 > len(data) {
		return
	}
	var raw [16]byte
	copy(raw[:], data[off:off+nbytes])
	off += nbytes
	pfx, ok := prefixset.FromRaw(raw[:addrLen], fam, plen)
	if !ok {
		return
	}
	count := int(be16(data[off:]))
	off += 2
	x.stats.ribEntries.Add(uint64(count))
	for i := 0; i < count; i++ {
		if off+6 > len(data) {
			return
		}
		off += 2
		off += 4
		if addpath {
			if off+4 > len(data) {
				return
			}
			off += 4
		}
		if off+2 > len(data) {
			return
		}
		alen := int(be16(data[off:]))
		off += 2
		if off+alen > len(data) {
			return
		}
		attrs := data[off : off+alen]
		off += alen
		mask := x.maskForPath(attrs, true)
		if mask == 0 {
			continue
		}
		x.stats.matches.Add(1)
		x.capture.Add(pfx, mask, j.srcIdx, false)
	}
}

func updateFlags(sub uint16) (as4, addpath, ok bool) {
	switch sub {
	case subBGP4MPMessage, subBGP4MPMessageLocal:
		return false, false, true
	case subBGP4MPMessageAS4, subBGP4MPMessageAS4Local:
		return true, false, true
	case subBGP4MPMessageAddPath, subBGP4MPMessageLocalAddPath:
		return false, true, true
	case subBGP4MPMessageAS4AddPath, subBGP4MPMessageAS4LocalAddPath:
		return true, true, true
	}
	return false, false, false
}

func (x *Extractor) handleUpdateMessage(data []byte, sub uint16, srcIdx int) {
	x.stats.updateMsgs.Add(1)
	as4, addpath, ok := updateFlags(sub)
	if !ok {
		return
	}
	off := 0
	if as4 {
		off += 8
	} else {
		off += 4
	}
	if off+4 > len(data) {
		return
	}
	off += 2
	afi := int(be16(data[off:]))
	off += 2
	ipLen := 0
	switch afi {
	case 1:
		ipLen = 4
	case 2:
		ipLen = 16
	default:
		return
	}
	off += 2 * ipLen
	if off+19 > len(data) {
		return
	}
	mlen := int(be16(data[off+16:]))
	if mlen < 19 || off+mlen > len(data) {
		return
	}
	msg := data[off : off+mlen]
	if msg[18] != 2 {
		return
	}
	p := msg[19:]
	if len(p) < 2 {
		return
	}
	wlen := int(be16(p))
	p = p[2:]
	if wlen > len(p) {
		return
	}
	if wlen > 0 {
		x.walkNLRI(p[:wlen], 4, addpath, 0, srcIdx, true)
	}
	p = p[wlen:]
	if len(p) < 2 {
		return
	}
	alen := int(be16(p))
	p = p[2:]
	if alen > len(p) {
		return
	}
	attrs := p[:alen]
	p = p[alen:]
	mask := x.maskForPath(attrs, as4)
	if mask != 0 {
		x.walkNLRI(p, 4, addpath, mask, srcIdx, false)
	}
	x.scanMP(attrs, addpath, mask, srcIdx)
}

func (x *Extractor) scanMP(attrs []byte, addpath bool, mask uint64, srcIdx int) {
	p := attrs
	for len(p) >= 3 {
		flags := p[0]
		typ := p[1]
		var alen int
		if flags&0x10 != 0 {
			if len(p) < 4 {
				return
			}
			alen = int(be16(p[2:]))
			p = p[4:]
		} else {
			alen = int(p[2])
			p = p[3:]
		}
		if alen > len(p) {
			return
		}
		v := p[:alen]
		p = p[alen:]
		switch typ {
		case 14:
			if len(v) < 5 {
				continue
			}
			afi := int(be16(v))
			safi := v[2]
			nhLen := int(v[3])
			if safi != 1 || (afi != 1 && afi != 2) {
				continue
			}
			if 4+nhLen+1 > len(v) {
				continue
			}
			rest := v[4+nhLen+1:]
			fam := 4
			if afi == 2 {
				fam = 6
			}
			if mask != 0 {
				x.walkNLRI(rest, fam, addpath, mask, srcIdx, false)
			}
		case 15:
			if len(v) < 3 {
				continue
			}
			afi := int(be16(v))
			safi := v[2]
			if safi != 1 || (afi != 1 && afi != 2) {
				continue
			}
			fam := 4
			if afi == 2 {
				fam = 6
			}
			x.walkNLRI(v[3:], fam, addpath, 0, srcIdx, true)
		}
	}
}

func (x *Extractor) walkNLRI(buf []byte, fam int, addpath bool, mask uint64, srcIdx int, withdraw bool) {
	addrLen := 4
	maxBits := 32
	if fam == 6 {
		addrLen = 16
		maxBits = 128
	}
	p := buf
	for len(p) > 0 {
		if addpath {
			if len(p) < 5 {
				return
			}
			p = p[4:]
		}
		plen := int(p[0])
		p = p[1:]
		if plen < 0 || plen > maxBits {
			return
		}
		nbytes := (plen + 7) / 8
		if nbytes > len(p) {
			return
		}
		var raw [16]byte
		copy(raw[:], p[:nbytes])
		p = p[nbytes:]
		pfx, ok := prefixset.FromRaw(raw[:addrLen], fam, plen)
		if !ok {
			continue
		}
		if withdraw {
			if x.applyUpdates {
				x.stats.withdrawn.Add(1)
				x.capture.Withdraw(pfx)
			}
			continue
		}
		x.stats.announced.Add(1)
		x.capture.Add(pfx, mask, srcIdx, true)
	}
}

func (x *Extractor) maskForPath(attrs []byte, as4 bool) uint64 {
	asPath, as4Path := splitPathAttrs(attrs)
	if len(as4Path) >= 2 {
		if m := x.maskForSegments(as4Path, 4); m != 0 {
			return m
		}
	}
	if len(asPath) == 0 {
		return 0
	}
	asnLen := 2
	if as4 {
		asnLen = 4
	}
	if !validPathSegments(asPath, asnLen) {
		alt := 4
		if asnLen == 4 {
			alt = 2
		}
		if validPathSegments(asPath, alt) {
			asnLen = alt
		}
	}
	return x.maskForSegments(asPath, asnLen)
}

func splitPathAttrs(attrs []byte) (asPath, as4Path []byte) {
	p := attrs
	for len(p) >= 3 {
		flags := p[0]
		typ := p[1]
		var alen int
		if flags&0x10 != 0 {
			if len(p) < 4 {
				break
			}
			alen = int(be16(p[2:]))
			p = p[4:]
		} else {
			alen = int(p[2])
			p = p[3:]
		}
		if alen > len(p) {
			break
		}
		v := p[:alen]
		p = p[alen:]
		switch typ {
		case 2:
			asPath = v
		case 17:
			as4Path = v
		}
	}
	return asPath, as4Path
}

func validPathSegments(seg []byte, asnLen int) bool {
	off := 0
	seen := false
	for off+2 <= len(seg) {
		t := seg[off]
		c := int(seg[off+1])
		off += 2
		if t < 1 || t > 4 || c == 0 {
			return false
		}
		need := c * asnLen
		if off+need > len(seg) {
			return false
		}
		if t == 1 || t == 2 {
			for i := 0; i < c; i++ {
				if asnOf(seg[off+i*asnLen:], asnLen) == 0 {
					return false
				}
			}
		}
		seen = true
		off += need
	}
	return seen && off == len(seg)
}

func (x *Extractor) maskForSegments(seg []byte, asnLen int) uint64 {
	if x.matchOrigin {
		return x.maskForOrigin(seg, asnLen)
	}
	var mask uint64
	off := 0
	for off+2 <= len(seg) {
		t := seg[off]
		c := int(seg[off+1])
		off += 2
		need := c * asnLen
		if need < 0 || off+need > len(seg) {
			break
		}
		if t == 1 || t == 2 {
			for i := 0; i < c; i++ {
				mask |= x.asnBits[asnOf(seg[off+i*asnLen:], asnLen)]
			}
		}
		off += need
	}
	return mask
}

func (x *Extractor) maskForOrigin(seg []byte, asnLen int) uint64 {
	var lastType byte
	lastOff, lastCount := 0, 0
	off := 0
	for off+2 <= len(seg) {
		t := seg[off]
		c := int(seg[off+1])
		off += 2
		need := c * asnLen
		if need < 0 || off+need > len(seg) {
			break
		}
		if t == 1 || t == 2 {
			lastType = t
			lastOff = off
			lastCount = c
		}
		off += need
	}
	if lastType == 0 || lastCount == 0 {
		return 0
	}
	if lastType == 2 {
		pos := lastOff + (lastCount-1)*asnLen
		return x.asnBits[asnOf(seg[pos:], asnLen)]
	}
	var mask uint64
	for i := 0; i < lastCount; i++ {
		pos := lastOff + i*asnLen
		mask |= x.asnBits[asnOf(seg[pos:], asnLen)]
	}
	return mask
}

func asnOf(b []byte, asnLen int) uint32 {
	if asnLen == 4 {
		if len(b) < 4 {
			return 0
		}
		return be32(b)
	}
	if len(b) < 2 {
		return 0
	}
	return uint32(be16(b))
}
