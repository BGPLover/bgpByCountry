package main

import (
	"bufio"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"bgpTableExtratTool/internal/config"
	"bgpTableExtratTool/internal/emit"
	"bgpTableExtratTool/internal/logx"
	"bgpTableExtratTool/internal/prefixset"
)

func readPrefixFile(path string) ([]netip.Prefix, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	var lines []string
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	out, err := prefixset.ParseAll(lines)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

func unionPrefixes(a, b []netip.Prefix) []netip.Prefix {
	seen := make(map[netip.Prefix]struct{}, len(a)+len(b))
	out := make([]netip.Prefix, 0, len(a)+len(b))
	for _, list := range [][]netip.Prefix{a, b} {
		for _, p := range list {
			if _, ok := seen[p]; ok {
				continue
			}
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	prefixset.Sort(out)
	return out
}

func cmdRetable(args []string) int {
	fs := flag.NewFlagSet("retable", flag.ContinueOnError)
	cfgPath := fs.String("c", "config.txt", "config file")
	dir := fs.String("dir", "artifacts", "artifact directory")
	write := fs.Bool("write", false, "write the recomputed tables into -dir")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		logx.Error("%v", err)
		return 1
	}
	logx.SetLevel(cfg.Logging)
	for _, g := range cfg.Groups {
		for _, fam := range []string{"IPv4", "IPv6"} {
			vaguePath := filepath.Join(*dir, g.ID, fmt.Sprintf("%sVagueTable_%s.txt", g.ID, fam))
			precPath := filepath.Join(*dir, g.ID, fmt.Sprintf("%sPreciesTable_%s.txt", g.ID, fam))
			vagueOld, err := readPrefixFile(vaguePath)
			if err != nil {
				logx.Error("%s: %v", vaguePath, err)
				continue
			}
			precOld, err := readPrefixFile(precPath)
			if err != nil {
				logx.Error("%s: %v", precPath, err)
				continue
			}
			full := unionPrefixes(vagueOld, precOld)
			maxLen := cfg.VagueMax4
			if fam == "IPv6" {
				maxLen = cfg.VagueMax6
			}
			vague, precise, dropped, patched := prefixset.BuildTables(full, maxLen)
			fullCov := prefixset.MergedCoverage(full)
			ok := fullCov == prefixset.MergedCoverage(vague) && fullCov == prefixset.MergedCoverage(precise)
			logx.Info("%s %s: union=%d -> vague=%d (patched %d) precise=%d (dropped %d) coverage_equal=%v addrs=%s",
				strings.ToUpper(g.ID), fam, len(full), len(vague), patched, len(precise), dropped, ok, fullCov.String())
			if *write {
				if err := emit.WriteFileAtomic(vaguePath, prefixset.Lines(vague)); err != nil {
					logx.Error("%v", err)
				}
				if err := emit.WriteFileAtomic(precPath, prefixset.Lines(precise)); err != nil {
					logx.Error("%v", err)
				}
			}
		}
	}
	return 0
}
