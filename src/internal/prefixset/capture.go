package prefixset

import (
	"net/netip"
	"sync"
)

type Value struct {
	Groups uint64
	Lo     uint64
	Hi     uint64
}

func (v Value) SourceCount() int {
	n := 0
	for x := v.Lo; x != 0; x &= x - 1 {
		n++
	}
	for x := v.Hi; x != 0; x &= x - 1 {
		n++
	}
	return n
}

func (v *Value) AddSource(idx int) {
	if idx < 0 {
		return
	}
	if idx < 64 {
		v.Lo |= 1 << uint(idx)
	} else if idx < 128 {
		v.Hi |= 1 << uint(idx-64)
	}
}

func (v *Value) Merge(o Value) {
	v.Groups |= o.Groups
	v.Lo |= o.Lo
	v.Hi |= o.Hi
}

type Snapshot map[netip.Prefix]Value

type Capture struct {
	shards [512]shard
}

type shard struct {
	mu   sync.Mutex
	base map[netip.Prefix]Value
	dyn  map[netip.Prefix]Value
}

func shardIndex(p netip.Prefix) uint32 {
	a := p.Addr().As16()
	var h uint32 = 2166136261
	for _, b := range a {
		h = (h ^ uint32(b)) * 16777619
	}
	return h & 511
}

func (c *Capture) Add(p netip.Prefix, mask uint64, srcIdx int, dynamic bool) {
	s := &c.shards[shardIndex(p)]
	s.mu.Lock()
	if dynamic {
		if s.dyn == nil {
			s.dyn = make(map[netip.Prefix]Value, 64)
		}
		v := s.dyn[p]
		v.Groups |= mask
		v.AddSource(srcIdx)
		s.dyn[p] = v
	} else {
		if s.base == nil {
			s.base = make(map[netip.Prefix]Value, 64)
		}
		v := s.base[p]
		v.Groups |= mask
		v.AddSource(srcIdx)
		s.base[p] = v
	}
	s.mu.Unlock()
}

func (c *Capture) Withdraw(p netip.Prefix) {
	s := &c.shards[shardIndex(p)]
	s.mu.Lock()
	if s.dyn != nil {
		delete(s.dyn, p)
	}
	s.mu.Unlock()
}

func (c *Capture) Snapshot() Snapshot {
	out := make(Snapshot, 1<<16)
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		for p, v := range s.base {
			out[p] = v
		}
		for p, v := range s.dyn {
			cur := out[p]
			cur.Merge(v)
			out[p] = cur
		}
		s.mu.Unlock()
	}
	return out
}
