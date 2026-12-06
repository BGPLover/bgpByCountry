package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"bgpTableExtratTool/internal/config"
	"bgpTableExtratTool/internal/emit"
	"bgpTableExtratTool/internal/feeds"
	"bgpTableExtratTool/internal/logx"
	"bgpTableExtratTool/internal/mrt"
	"bgpTableExtratTool/internal/prefixset"
)

type runOptions struct {
	Force      bool
	DryRun     bool
	DirOvr     string
	CacheOvr   string
	ThreadsOvr int
	SourcesOvr []string
	UpdatesOvr *bool
}

func processAll(ctx context.Context, client *http.Client, x *mrt.Extractor, files []*feeds.File, cfg *config.Config, force bool) (downloaded, failed int) {
	dlSem := make(chan struct{}, cfg.DownloadThreads)
	feedSem := make(chan struct{}, cfg.EffFeedThreads())

	var (
		hostMu   sync.Mutex
		hostSems = map[string]chan struct{}{}
	)
	hostSem := func(rawURL string) chan struct{} {
		host := ""
		if u, err := url.Parse(rawURL); err == nil {
			host = u.Host
		}
		hostMu.Lock()
		defer hostMu.Unlock()
		if s, ok := hostSems[host]; ok {
			return s
		}
		limit := 4
		if strings.Contains(host, "cgtf") {
			limit = 1
		}
		if strings.Contains(host, "pch.net") {
			limit = 8
		}
		s := make(chan struct{}, limit)
		hostSems[host] = s
		return s
	}

	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ok  int
		bad int
	)
	for _, f := range files {
		wg.Add(1)
		go func(f *feeds.File) {
			defer wg.Done()
			hs := hostSem(f.URL)
			dlSem <- struct{}{}
			hs <- struct{}{}
			dctx := ctx
			var cancelTimeout context.CancelFunc
			if cfg.FileTimeoutSec > 0 {
				dctx, cancelTimeout = context.WithTimeout(ctx, time.Duration(cfg.FileTimeoutSec)*time.Second)
			}
			p, err := feeds.Download(dctx, client, f, cfg, force)
			if cancelTimeout != nil {
				cancelTimeout()
			}
			<-hs
			<-dlSem
			if err != nil {
				mu.Lock()
				bad++
				mu.Unlock()
				logx.Error("download %s: %v", path.Base(f.URL), err)
				return
			}
			if st, err := os.Stat(p); err != nil || st.Size() < 1024 {
				mu.Lock()
				bad++
				mu.Unlock()
				logx.Error("download %s: file missing or too small", path.Base(f.URL))
				return
			}
			mu.Lock()
			ok++
			mu.Unlock()
			feedSem <- struct{}{}
			err = x.FeedFile(ctx, p, f.SrcIdx, f.Format)
			<-feedSem
			if err != nil {
				logx.Error("parse %s: %v", path.Base(p), err)
				_ = os.Remove(p)
			}
		}(f)
	}
	wg.Wait()
	return ok, bad
}

func reportSources(cfg *config.Config, files []*feeds.File, snapshot prefixset.Snapshot) {
	names := map[int]string{}
	for _, f := range files {
		names[f.SrcIdx] = f.Source.ID
	}
	unique := map[int]int{}
	multi := 0
	groupSingle := make([]int, len(cfg.Groups))
	for _, v := range snapshot {
		if v.SourceCount() > 1 {
			multi++
			continue
		}
		bit := -1
		if v.Lo != 0 {
			for i := 0; i < 64; i++ {
				if v.Lo&(1<<uint(i)) != 0 {
					bit = i
					break
				}
			}
		} else if v.Hi != 0 {
			for i := 0; i < 64; i++ {
				if v.Hi&(1<<uint(i)) != 0 {
					bit = i + 64
					break
				}
			}
		}
		if bit < 0 {
			continue
		}
		unique[bit]++
		for gi, g := range cfg.Groups {
			if v.Groups&g.Bit != 0 {
				groupSingle[gi]++
			}
		}
	}
	single := 0
	for _, n := range unique {
		single += n
	}
	logx.Info("cross-check: %d prefixes (%d%%) are seen by exactly ONE source, %d by two or more",
		single, pct(single, len(snapshot)), multi)
	for gi, g := range cfg.Groups {
		logx.Info("  group %s: %d single-source prefixes", strings.ToUpper(g.ID), groupSingle[gi])
	}
	type kv struct {
		idx int
		n   int
	}
	list := make([]kv, 0, len(unique))
	for k, n := range unique {
		list = append(list, kv{k, n})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].n > list[j].n })
	shown := 0
	for _, e := range list {
		if shown >= 8 || e.n == 0 {
			break
		}
		logx.Info("  %-30s contributes %6d prefixes no other source sees", names[e.idx], e.n)
		shown++
	}
}

func pct(n, total int) int {
	if total == 0 {
		return 0
	}
	return n * 100 / total
}

func absPath(p string) (string, error) { return filepath.Abs(p) }

func runExtraction(ctx context.Context, cfg *config.Config, opts runOptions) error {
	if opts.ThreadsOvr > 0 {
		cfg.Threads = opts.ThreadsOvr
	}
	if opts.DirOvr != "" {
		abs, err := absPath(opts.DirOvr)
		if err != nil {
			return err
		}
		cfg.Directory = abs
	}
	if opts.CacheOvr != "" {
		abs, err := absPath(opts.CacheOvr)
		if err != nil {
			return err
		}
		cfg.CacheDir = abs
	}
	if len(opts.SourcesOvr) > 0 {
		cfg.Sources = opts.SourcesOvr
	}
	if opts.UpdatesOvr != nil {
		cfg.Updates = *opts.UpdatesOvr
	}

	started := time.Now()
	client := feeds.Client(time.Duration(cfg.TimeoutSec) * time.Second)
	srcs, err := feeds.ExpandSources(ctx, client, cfg.Sources, cfg)
	if err != nil {
		return err
	}
	logx.Info("%s %s", toolName, toolVersion)
	logx.Info("config=%s", cfg.Path)
	logx.Info("threads=%d extraction, %d feed, %d download", cfg.EffThreads(), cfg.EffFeedThreads(), cfg.DownloadThreads)
	logx.Info("match mode: %s, groups: %s", cfg.MatchMode, cfg.GroupsSummary())
	logx.Info("sources: %s (%d)", strings.Join(cfg.Sources, ","), len(srcs))
	logx.Info("output directory: %s", cfg.Directory)
	logx.Info("big-prefix threshold: IPv4 <= /%d, IPv6 <= /%d", cfg.VagueMax4, cfg.VagueMax6)

	ribs, err := feeds.ResolveAll(ctx, client, srcs, cfg)
	if err != nil {
		return err
	}

	files := ribs
	srcIndex := map[string]int{}
	for _, f := range ribs {
		if _, ok := srcIndex[f.Source.ID]; !ok {
			if len(srcIndex) >= 128 {
				return errors.New("too many sources (max 128)")
			}
			srcIndex[f.Source.ID] = len(srcIndex)
		}
	}
	if cfg.Updates {
		var upd []*feeds.File
		for _, rib := range ribs {
			list, err := feeds.ResolveUpdates(ctx, client, rib.Source, rib.TS, cfg.MaxUpdates, cfg)
			if err != nil {
				logx.Error("updates for %s: %v", rib.Source.ID, err)
				continue
			}
			logx.Info("updates for %s: %d archive(s)", rib.Source.ID, len(list))
			upd = append(upd, list...)
		}
		sort.SliceStable(upd, func(i, j int) bool { return upd[i].TS.Before(upd[j].TS) })
		files = append(files, upd...)
	}

	if opts.DryRun {
		for _, f := range files {
			logx.Info("would download %s (%s, %s)", f.URL, f.Kind, f.Format)
		}
		return nil
	}
	for _, f := range files {
		f.SrcIdx = srcIndex[f.Source.ID]
	}

	capture := &prefixset.Capture{}
	groups := make([]mrt.GroupMask, 0, len(cfg.Groups))
	for _, g := range cfg.Groups {
		groups = append(groups, mrt.GroupMask{Bit: g.Bit, ASNs: g.ASNs})
	}
	x := mrt.NewExtractor(cfg.EffThreads(), groups, cfg.MatchMode == "origin", cfg.Updates, capture)
	x.Start()
	downloaded, failed := processAll(ctx, client, x, files, cfg, opts.Force)
	x.Stop()
	if downloaded == 0 {
		return errors.New("no MRT archive available, aborting (artifacts left untouched)")
	}
	if failed > 0 {
		logx.Error("%d archive(s) could not be processed", failed)
	}
	st := x.Stats()
	logx.Info("MRT records=%d rib_records=%d rib_entries=%d matches=%d announced=%d withdrawn=%d unreadable=%d",
		st.Records, st.RIBRecords, st.RIBEntries, st.Matches, st.Announced, st.Withdrawn, st.ParseErrs)

	snapshot := capture.Snapshot()
	if len(snapshot) == 0 {
		return errors.New("no prefix matched any configured ASN, artifacts left untouched")
	}
	logx.Info("unique matching prefixes: %d", len(snapshot))
	reportSources(cfg, files, snapshot)

	summary, err := emit.Write(cfg, snapshot)
	if err != nil {
		return err
	}
	logx.Info("artifacts written under %s", cfg.Directory)
	for _, line := range summary {
		logx.Info("%s", line)
	}
	if !cfg.KeepCache {
		removed := 0
		for _, f := range files {
			if err := os.Remove(feeds.CachePath(cfg.CacheDir, f)); err == nil {
				removed++
			}
		}
		logx.Info("KeepCache=disabled: removed %d cached archive(s)", removed)
	}
	logx.Info("done in %.1fs", time.Since(started).Seconds())
	return nil
}
