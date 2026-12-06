package feeds

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"bgpTableExtratTool/internal/config"
	"bgpTableExtratTool/internal/logx"
)

const (
	hostPCH     = "https://downloads.pch.net"
	pchAPIBase  = hostPCH + "/api/files/"
	pchFileBase = hostPCH + "/files/"
)

type pchEntry struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Size  int64  `json:"size"`
	Mtime string `json:"mtime"`
}

func pchList(ctx context.Context, client *http.Client, cfg *config.Config, rel string) ([]pchEntry, error) {
	body, err := getBody(ctx, client, pchAPIBase+rel+"/", cfg.Retries)
	if err != nil {
		return nil, err
	}
	var entries []pchEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, fmt.Errorf("pch listing %s: %w", rel, err)
	}
	return entries, nil
}

func pchSnapshotDir(fam int, t time.Time) string {
	prefix := "IPv4"
	if fam == 6 {
		prefix = "IPv6"
	}
	return fmt.Sprintf("Routing_Data/%s_daily_snapshots/%04d/%02d", prefix, t.Year(), int(t.Month()))
}

func discoverPCHPops(ctx context.Context, client *http.Client, cfg *config.Config) []string {
	rel := pchSnapshotDir(4, time.Now().UTC())
	entries, err := pchList(ctx, client, cfg, rel)
	if err != nil {
		logx.Error("discover pch pops: %v", err)
		return nil
	}
	var pops []string
	for _, e := range entries {
		if e.Type == "directory" && strings.HasPrefix(e.Name, "route-collector") {
			pops = append(pops, e.Name)
		}
	}
	sort.Strings(pops)
	if len(pops) == 0 {
		return nil
	}
	seed := cfg.PchSeed
	if seed == 0 {
		seed = time.Now().UnixNano()
	}
	rnd := rand.New(rand.NewSource(seed))
	rnd.Shuffle(len(pops), func(i, j int) { pops[i], pops[j] = pops[j], pops[i] })
	n := cfg.PchPops
	if n > len(pops) {
		n = len(pops)
	}
	if n <= 0 {
		n = 4
	}
	candN := n * 12
	if candN > len(pops) {
		candN = len(pops)
	}
	type scored struct {
		name string
		size int64
	}
	list := make([]scored, 0, candN)
	for _, p := range pops[:candN] {
		list = append(list, scored{name: p, size: pchLatestSize(ctx, client, cfg, p, 4)})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].size > list[j].size })
	chosen := make([]string, 0, n)
	for i := 0; i < n && i < len(list); i++ {
		if list[i].size <= 0 {
			continue
		}
		chosen = append(chosen, list[i].name)
	}
	if len(chosen) == 0 {
		chosen = pops[:n]
	}
	sort.Strings(chosen)
	sizes := make([]string, 0, len(chosen))
	for _, name := range chosen {
		for _, s := range list {
			if s.name == name {
				sizes = append(sizes, fmt.Sprintf("%s=%s", name, logx.HumanBytes(uint64(s.size))))
			}
		}
	}
	logx.Info("pch: sampled %d/%d POPs (seed %d): %s", len(chosen), len(pops), seed, strings.Join(sizes, ", "))
	return chosen
}

func pchLatestSize(ctx context.Context, client *http.Client, cfg *config.Config, pop string, fam int) int64 {
	for _, month := range monthCandidates(time.Now().UTC(), 2) {
		rel := pchSnapshotDir(fam, month)
		entries, err := pchList(ctx, client, cfg, rel+"/"+pop)
		if err != nil {
			continue
		}
		var best int64
		for _, e := range entries {
			if e.Type == "file" && e.Size > best {
				best = e.Size
			}
		}
		if best > 0 {
			return best
		}
	}
	return 0
}

var rePCHDate = regexp.MustCompile(`(\d{4})\.(\d{2})\.(\d{2})\.gz$`)

func resolvePCHFiles(ctx context.Context, client *http.Client, s Source, cfg *config.Config, want int) ([]*File, error) {
	var out []*File
	minAge := time.Duration(cfg.MinAgeMinutes) * time.Minute
	maxAge := time.Duration(cfg.FreshnessHours) * time.Hour
	now := time.Now().UTC()
	for _, fam := range []int{4, 6} {
		suffix := fmt.Sprintf("-ipv%d_bgp_routes.", fam)
		for _, month := range monthCandidates(now, 2) {
			rel := pchSnapshotDir(fam, month)
			entries, err := pchList(ctx, client, cfg, rel+"/"+s.Collector)
			if err != nil {
				continue
			}
			type cand struct {
				ts   time.Time
				name string
			}
			var cands []cand
			for _, e := range entries {
				if e.Type != "file" || !strings.Contains(e.Name, suffix) {
					continue
				}
				m := rePCHDate.FindStringSubmatch(e.Name)
				if m == nil {
					continue
				}
				y, _ := strconv.Atoi(m[1])
				mo, _ := strconv.Atoi(m[2])
				d, _ := strconv.Atoi(m[3])
				cands = append(cands, cand{ts: time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC), name: e.Name})
			}
			sort.Slice(cands, func(i, j int) bool { return cands[i].ts.Before(cands[j].ts) })
			if len(cands) == 0 {
				continue
			}
			picked := 0
			for i := len(cands) - 1; i >= 0 && picked < want; i-- {
				c := cands[i]
				if minAge > 0 && time.Since(c.ts) < minAge {
					continue
				}
				if maxAge > 0 && time.Since(c.ts) > maxAge {
					continue
				}
				u, err := url.JoinPath(pchFileBase+rel+"/"+s.Collector, c.name)
				if err != nil {
					continue
				}
				out = append(out, &File{
					Source: s,
					URL:    u,
					Name:   c.name,
					TS:     c.ts,
					Kind:   "rib",
					Format: "pch",
				})
				picked++
			}
			if picked > 0 {
				break
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no pch snapshot for %s", s.Collector)
	}
	return out, nil
}
