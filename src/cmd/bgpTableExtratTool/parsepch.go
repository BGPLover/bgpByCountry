package main

import (
	"bufio"
	"flag"
	"net/netip"
	"strings"

	"bgpTableExtratTool/internal/config"
	"bgpTableExtratTool/internal/logx"
	"bgpTableExtratTool/internal/mrt"
	"bgpTableExtratTool/internal/prefixset"
)

func cmdParsePCH(args []string) int {
	fs := flag.NewFlagSet("parse-pch", flag.ContinueOnError)
	cfgPath := fs.String("c", "config.txt", "config file")
	limit := fs.Int("limit", 8, "sample prefixes per group")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		logx.Error("usage: parse-pch [-c config.txt] <file.gz>")
		return 2
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		logx.Error("%v", err)
		return 1
	}
	logx.SetLevel(cfg.Logging)

	groups := make([]mrt.GroupMask, 0, len(cfg.Groups))
	for _, g := range cfg.Groups {
		groups = append(groups, mrt.GroupMask{Bit: g.Bit, ASNs: g.ASNs})
	}
	x := mrt.NewExtractor(1, groups, cfg.MatchMode == "origin", false, &prefixset.Capture{})

	r, err := mrt.OpenArchive(fs.Arg(0))
	if err != nil {
		logx.Error("%v", err)
		return 1
	}
	defer r.Close()

	br := bufio.NewReaderSize(r, 1<<20)
	var lines, matched int64
	seen := map[netip.Prefix]uint64{}
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			lines++
			if pfx, mask, ok := x.ParsePCHLine(line); ok && mask != 0 {
				matched++
				seen[pfx] |= mask
			}
		}
		if err != nil {
			break
		}
	}
	logx.Info("lines=%d matched=%d unique=%d", lines, matched, len(seen))
	for _, g := range cfg.Groups {
		n, shown := 0, 0
		for p, m := range seen {
			if m&g.Bit == 0 {
				continue
			}
			n++
			if shown < *limit {
				logx.Info("  %s: %s", strings.ToUpper(g.ID), p)
				shown++
			}
		}
		logx.Info("group %s: %d prefixes", strings.ToUpper(g.ID), n)
	}
	return 0
}
