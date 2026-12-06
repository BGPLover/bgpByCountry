package mrt

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"

	"bgpTableExtratTool/internal/logx"
)

func (x *Extractor) ParsePCHLine(line string) (netip.Prefix, uint64, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return netip.Prefix{}, 0, false
	}
	if fields[0] == "Network" || strings.HasPrefix(fields[0], "BGP") {
		return netip.Prefix{}, 0, false
	}
	pi := -1
	var pfx netip.Prefix
	for i := 0; i < len(fields) && i < 3; i++ {
		if !strings.Contains(fields[i], "/") {
			continue
		}
		p, err := netip.ParsePrefix(trimStatusPrefix(fields[i]))
		if err != nil {
			continue
		}
		pi = i
		pfx = p.Masked()
		break
	}
	if pi < 0 || pfx.Bits() == 0 {
		return netip.Prefix{}, 0, false
	}
	end := len(fields)
	if end > 0 {
		switch fields[end-1] {
		case "i", "e", "?":
			end--
		}
	}
	var (
		mask uint64
		last uint32
	)
	for i := pi + 1; i < end; i++ {
		tok := fields[i]
		if strings.ContainsAny(tok, ".:/*=>%@") {
			continue
		}
		for _, n := range asnNumbers(tok) {
			last = n
			if !x.matchOrigin {
				mask |= x.asnBits[n]
			}
		}
	}
	if x.matchOrigin {
		mask = x.asnBits[last]
	}
	return pfx, mask, true
}

func asnNumbers(tok string) []uint32 {
	var out []uint32
	i := 0
	for i < len(tok) {
		for i < len(tok) && (tok[i] < '0' || tok[i] > '9') {
			i++
		}
		start := i
		for i < len(tok) && tok[i] >= '0' && tok[i] <= '9' {
			i++
		}
		if i > start {
			if v, err := strconv.ParseUint(tok[start:i], 10, 32); err == nil {
				out = append(out, uint32(v))
			}
		}
	}
	return out
}

func trimStatusPrefix(tok string) string {
	i := 0
	for i < len(tok) && strings.IndexByte("0123456789abcdefABCDEF:.", tok[i]) < 0 {
		i++
	}
	return tok[i:]
}

func (x *Extractor) feedPCHFile(ctx context.Context, localPath string, srcIdx int) error {
	lr, err := openArchive(localPath)
	if err != nil {
		return fmt.Errorf("%s: %w", localBase(localPath), err)
	}
	defer lr.Close()

	br := bufio.NewReaderSize(lr, 1<<20)
	var (
		lines, matched int64
		bytes          int64
	)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			lines++
			bytes += int64(len(line))
			if pfx, mask, ok := x.ParsePCHLine(line); ok && mask != 0 {
				matched++
				x.stats.matches.Add(1)
				x.capture.Add(pfx, mask, srcIdx, false)
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("%s: %w", localBase(localPath), err)
		}
	}
	x.stats.records.Add(uint64(lines))
	x.stats.bytesIn.Add(uint64(bytes))
	logx.Info("parsed %s: %s text, %d lines, %d matched", localBase(localPath), logx.HumanBytes(uint64(bytes)), lines, matched)
	return nil
}

func localBase(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}
