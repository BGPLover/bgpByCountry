package feeds

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"bgpTableExtratTool/internal/config"
	"bgpTableExtratTool/internal/logx"
)

const (
	hostRouteViews = "https://archive.routeviews.org"
	hostRIS        = "https://data.ris.ripe.net"
	hostCGTF       = "https://bgp.cgtf.net"
	userAgent      = "bgpTableExtratTool/1.0 (MRT prefix extraction)"
)

type Source struct {
	ID        string
	Kind      string
	Collector string
	DirectURL string
}

type File struct {
	Source Source
	URL    string
	Name   string
	TS     time.Time
	Kind   string
	Format string
	SrcIdx int
}

func parseSourceToken(tok string) (Source, error) {
	t := strings.TrimSpace(tok)
	if t == "" {
		return Source{}, errors.New("empty source")
	}
	if strings.Contains(t, "://") {
		return Source{ID: sanitizeName(t), Kind: "direct", DirectURL: t}, nil
	}
	lower := strings.ToLower(t)
	switch {
	case strings.HasPrefix(lower, "ris:"):
		name := lower[len("ris:"):]
		if name == "" {
			return Source{}, fmt.Errorf("source %q: missing RIS collector", tok)
		}
		return Source{ID: sanitizeName(t), Kind: "ris", Collector: name}, nil
	case regexp.MustCompile(`^rrc\d+$`).MatchString(lower):
		return Source{ID: lower, Kind: "ris", Collector: lower}, nil
	case strings.HasPrefix(lower, "cgtf:"):
		name := lower[len("cgtf:"):]
		if name == "" {
			name = "collector2"
		}
		return Source{ID: sanitizeName(t), Kind: "cgtf", Collector: name}, nil
	case lower == "cgtf":
		return Source{ID: "cgtf", Kind: "cgtf", Collector: "collector2"}, nil
	case strings.HasPrefix(lower, "pch:") || lower == "pch":
		return Source{ID: sanitizeName(t), Kind: "pch", Collector: strings.TrimPrefix(lower, "pch:")}, nil
	default:
		return Source{ID: sanitizeName(t), Kind: "routeviews", Collector: lower}, nil
	}
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

var (
	reRVRIB      = regexp.MustCompile(`rib\.(\d{8})\.(\d{4})\.bz2`)
	reRVUpdates  = regexp.MustCompile(`updates\.(\d{8})\.(\d{4})\.bz2`)
	reRISRIB     = regexp.MustCompile(`bview\.(\d{8})\.(\d{4})\.gz`)
	reRISUpdates = regexp.MustCompile(`updates\.(\d{8})\.(\d{4})\.gz`)
	reCGTFRIB    = regexp.MustCompile(`rib\.(\d{8})\.(\d{4})\.mrt\.bz2`)
	reCGTFUps    = regexp.MustCompile(`updates\.(\d{8})\.(\d{4})\.mrt\.bz2`)
	reRVIndex    = regexp.MustCompile(`(?i)href="/([a-z0-9][a-z0-9._-]*)/bgpdata`)
)

func Client(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   24,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 90 * time.Second,
		DisableCompression:    true,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

func getBody(ctx context.Context, client *http.Client, rawURL string, retries int) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
			logx.Debug("retrying %s (%d/%d): %v", rawURL, attempt, retries, lastErr)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", userAgent)
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("HTTP %d for %s", resp.StatusCode, rawURL)
			if resp.StatusCode == http.StatusNotFound {
				return nil, lastErr
			}
			continue
		}
		return body, nil
	}
	return nil, lastErr
}

func monthCandidates(now time.Time, count int) []time.Time {
	out := make([]time.Time, 0, count)
	y, m, _ := now.UTC().Date()
	cur := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < count; i++ {
		out = append(out, cur)
		cur = cur.AddDate(0, -1, 0)
	}
	return out
}

func ribDir(s Source, month time.Time) []string {
	switch s.Kind {
	case "routeviews":
		mm := month.Format("2006.01")
		dirs := []string{fmt.Sprintf("%s/%s/bgpdata/%s/RIBS/", hostRouteViews, s.Collector, mm)}
		if s.Collector == "route-views2" {
			dirs = append(dirs, fmt.Sprintf("%s/bgpdata/%s/RIBS/", hostRouteViews, mm))
		}
		return dirs
	case "ris":
		return []string{fmt.Sprintf("%s/%s/%s/", hostRIS, s.Collector, month.Format("2006.01"))}
	case "cgtf":
		return []string{fmt.Sprintf("%s/%s/ribs/%s/", hostCGTF, s.Collector, month.Format("2006/01"))}
	}
	return nil
}

func updateDir(s Source, month time.Time) []string {
	switch s.Kind {
	case "routeviews":
		mm := month.Format("2006.01")
		dirs := []string{fmt.Sprintf("%s/%s/bgpdata/%s/UPDATES/", hostRouteViews, s.Collector, mm)}
		if s.Collector == "route-views2" {
			dirs = append(dirs, fmt.Sprintf("%s/bgpdata/%s/UPDATES/", hostRouteViews, mm))
		}
		return dirs
	case "ris":
		return []string{fmt.Sprintf("%s/%s/%s/", hostRIS, s.Collector, month.Format("2006.01"))}
	case "cgtf":
		return []string{fmt.Sprintf("%s/%s/updates/%s/", hostCGTF, s.Collector, month.Format("2006/01"))}
	}
	return nil
}

func ribRegexp(kind string) *regexp.Regexp {
	switch kind {
	case "routeviews":
		return reRVRIB
	case "ris":
		return reRISRIB
	default:
		return reCGTFRIB
	}
}

type listingItem struct {
	TS   time.Time
	Name string
}

func parseListing(body []byte, re *regexp.Regexp) []listingItem {
	seen := map[string]struct{}{}
	var out []listingItem
	for _, m := range re.FindAllSubmatch(body, -1) {
		name := string(m[0])
		if _, ok := seen[name]; ok {
			continue
		}
		ts, err := time.Parse("200601021504", string(m[1])+string(m[2]))
		if err != nil {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, listingItem{TS: ts, Name: name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TS.Before(out[j].TS) })
	return out
}

func discoverRouteViewsCollectors(ctx context.Context, client *http.Client, cfg *config.Config) []string {
	body, err := getBody(ctx, client, hostRouteViews+"/", cfg.Retries)
	if err != nil {
		logx.Error("discover routeviews collectors: %v", err)
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, m := range reRVIndex.FindAllSubmatch(body, -1) {
		name := strings.ToLower(string(m[1]))
		if name == "" || name == "dnszones" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func discoverRISCollectors(ctx context.Context, client *http.Client, cfg *config.Config) []string {
	month := monthCandidates(time.Now(), 1)[0]
	var (
		mu  sync.Mutex
		out []string
		wg  sync.WaitGroup
		sem = make(chan struct{}, 8)
	)
	for i := 0; i <= 30; i++ {
		name := fmt.Sprintf("rrc%02d", i)
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			u := fmt.Sprintf("%s/%s/%s/", hostRIS, name, month.Format("2006.01"))
			body, err := getBody(ctx, client, u, 0)
			if err != nil || len(parseListing(body, reRISRIB)) == 0 {
				return
			}
			mu.Lock()
			out = append(out, name)
			mu.Unlock()
		}(name)
	}
	wg.Wait()
	sort.Strings(out)
	return out
}

func discoverCGTFCollectors(ctx context.Context, client *http.Client, cfg *config.Config) []string {
	month := monthCandidates(time.Now(), 1)[0]
	var out []string
	for i := 1; i <= 8; i++ {
		name := fmt.Sprintf("collector%d", i)
		u := fmt.Sprintf("%s/%s/ribs/%s/", hostCGTF, name, month.Format("2006/01"))
		body, err := getBody(ctx, client, u, 0)
		if err != nil {
			continue
		}
		if len(parseListing(body, reCGTFRIB)) == 0 {
			continue
		}
		out = append(out, name)
	}
	return out
}

func ExpandSources(ctx context.Context, client *http.Client, tokens []string, cfg *config.Config) ([]Source, error) {
	var (
		all, rv, ris, cgtf, pch bool
		explicit                []Source
	)
	for _, tok := range tokens {
		switch strings.ToLower(strings.TrimSpace(tok)) {
		case "", "none":
			continue
		case "all", "*":
			all = true
		case "routeviews", "route-views", "rv":
			rv = true
		case "ris", "ripe", "ripe-ris":
			ris = true
		case "cgtf":
			cgtf = true
		case "pch":
			pch = true
		default:
			s, err := parseSourceToken(tok)
			if err != nil {
				return nil, err
			}
			explicit = append(explicit, s)
		}
	}
	var out []Source
	seen := map[string]struct{}{}
	add := func(s Source) {
		key := s.Kind + "/" + s.Collector
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	if all || rv {
		list := discoverRouteViewsCollectors(ctx, client, cfg)
		logx.Info("routeviews collectors discovered: %d", len(list))
		for _, c := range list {
			add(Source{ID: sanitizeName(c), Kind: "routeviews", Collector: c})
		}
	}
	if all || ris {
		list := discoverRISCollectors(ctx, client, cfg)
		logx.Info("ripe ris collectors active: %d", len(list))
		for _, c := range list {
			add(Source{ID: c, Kind: "ris", Collector: c})
		}
	}
	if all || cgtf {
		list := discoverCGTFCollectors(ctx, client, cfg)
		logx.Info("cgtf collectors active: %d", len(list))
		for _, c := range list {
			add(Source{ID: sanitizeName(c), Kind: "cgtf", Collector: c})
		}
	}
	if all || pch {
		list := discoverPCHPops(ctx, client, cfg)
		for _, p := range list {
			add(Source{ID: sanitizeName(p), Kind: "pch", Collector: p})
		}
	}
	for _, s := range explicit {
		add(s)
	}
	if len(out) == 0 {
		return nil, errors.New("no source configured or discoverable")
	}
	return out, nil
}

func resolveRIBs(ctx context.Context, client *http.Client, s Source, cfg *config.Config, want int) ([]*File, error) {
	if want < 1 {
		want = 1
	}
	if s.Kind == "direct" {
		return []*File{{Source: s, URL: s.DirectURL, Name: path.Base(s.DirectURL), Kind: "rib", Format: "mrt"}}, nil
	}
	if s.Kind == "pch" {
		return resolvePCHFiles(ctx, client, s, cfg, want)
	}
	re := ribRegexp(s.Kind)
	var found []*File
	for _, month := range monthCandidates(time.Now(), 3) {
		for _, dir := range ribDir(s, month) {
			body, err := getBody(ctx, client, dir, cfg.Retries)
			if err != nil {
				logx.Debug("%s: listing %s: %v", s.ID, dir, err)
				continue
			}
			items := parseListing(body, re)
			if len(items) == 0 {
				continue
			}
			minAge := time.Duration(cfg.MinAgeMinutes) * time.Minute
			ready := items
			if minAge > 0 {
				filtered := make([]listingItem, 0, len(items))
				for _, it := range items {
					if time.Since(it.TS) >= minAge {
						filtered = append(filtered, it)
					}
				}
				if len(filtered) > 0 {
					ready = filtered
				}
			}
			for i := len(ready) - 1; i >= 0 && len(found) < want; i-- {
				it := ready[i]
				u, err := url.JoinPath(dir, it.Name)
				if err != nil {
					continue
				}
				found = append(found, &File{Source: s, URL: u, Name: it.Name, TS: it.TS, Kind: "rib", Format: "mrt"})
			}
			if len(found) >= want {
				return found, nil
			}
		}
	}
	if len(found) == 0 && s.Kind == "ris" {
		u := fmt.Sprintf("%s/%s/latest-bview.gz", hostRIS, s.Collector)
		return []*File{{Source: s, URL: u, Name: "latest-bview.gz", Kind: "rib", Format: "mrt"}}, nil
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("no RIB file found for source %s", s.ID)
	}
	return found, nil
}

func ResolveUpdates(ctx context.Context, client *http.Client, s Source, after time.Time, limit int, cfg *config.Config) ([]*File, error) {
	if limit <= 0 || s.Kind == "direct" {
		return nil, nil
	}
	var re *regexp.Regexp
	switch s.Kind {
	case "routeviews":
		re = reRVUpdates
	case "ris":
		re = reRISUpdates
	default:
		re = reCGTFUps
	}
	var all []*File
	for _, month := range monthCandidates(time.Now(), 2) {
		for _, dir := range updateDir(s, month) {
			body, err := getBody(ctx, client, dir, cfg.Retries)
			if err != nil {
				logx.Debug("updates listing %s: %v", dir, err)
				continue
			}
			for _, it := range parseListing(body, re) {
				if !after.IsZero() && !it.TS.After(after) {
					continue
				}
				u, err := url.JoinPath(dir, it.Name)
				if err != nil {
					continue
				}
				all = append(all, &File{Source: s, URL: u, Name: it.Name, TS: it.TS, Kind: "updates", Format: "mrt"})
			}
		}
		if len(all) > 0 {
			break
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].TS.Before(all[j].TS) })
	if len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all, nil
}

func CachePath(cacheDir string, f *File) string {
	return filepath.Join(cacheDir, f.Source.ID+"_"+path.Base(f.Name))
}

func Download(ctx context.Context, client *http.Client, f *File, cfg *config.Config, force bool) (string, error) {
	dst := CachePath(cfg.CacheDir, f)
	if !force {
		if st, err := os.Stat(dst); err == nil && st.Size() > 1024 {
			logx.Debug("cache hit %s (%s)", filepath.Base(dst), logx.HumanBytes(uint64(st.Size())))
			return dst, nil
		}
	}
	if err := os.MkdirAll(cfg.CacheDir, 0o755); err != nil {
		return "", err
	}
	tmp := dst + ".part"
	var lastErr error
	for attempt := 0; attempt <= cfg.Retries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(attempt) * 3 * time.Second
			if lastErr != nil && strings.Contains(lastErr.Error(), "429") {
				backoff = time.Duration(attempt) * 20 * time.Second
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(backoff):
			}
			logx.Info("retry download %s (%d/%d)", path.Base(f.URL), attempt, cfg.Retries)
		}
		if err := fetchToFile(ctx, client, f.URL, tmp, time.Duration(cfg.IdleTimeoutSec)*time.Second); err != nil {
			lastErr = err
			continue
		}
		if err := os.Rename(tmp, dst); err != nil {
			lastErr = err
			continue
		}
		st, _ := os.Stat(dst)
		size := uint64(0)
		if st != nil {
			size = uint64(st.Size())
		}
		logx.Info("downloaded %-42s %-10s from %s", path.Base(dst), logx.HumanBytes(size), f.Source.ID)
		return dst, nil
	}
	_ = os.Remove(tmp)
	if lastErr == nil {
		lastErr = fmt.Errorf("download failed: %s", f.URL)
	}
	return "", lastErr
}

type idleTimeoutReader struct {
	r     io.Reader
	timer *time.Timer
	idle  time.Duration
}

func (x *idleTimeoutReader) Read(p []byte) (int, error) {
	n, err := x.r.Read(p)
	if n > 0 && x.timer != nil {
		x.timer.Reset(x.idle)
	}
	return n, err
}

func fetchToFile(ctx context.Context, client *http.Client, rawURL, dst string, idle time.Duration) error {
	if idle <= 0 {
		idle = 60 * time.Second
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(idle, cancel)
	defer timer.Stop()

	req, err := http.NewRequestWithContext(rctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d for %s", resp.StatusCode, rawURL)
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	buf := make([]byte, 1<<20)
	src := &idleTimeoutReader{r: resp.Body, timer: timer, idle: idle}
	written, err := io.CopyBuffer(out, src, buf)
	if err != nil {
		return err
	}
	if resp.ContentLength > 0 && written != resp.ContentLength {
		return fmt.Errorf("short read for %s: %d of %d bytes", rawURL, written, resp.ContentLength)
	}
	return out.Sync()
}

type resolveResult struct {
	src   Source
	files []*File
	err   error
}

func ResolveAll(ctx context.Context, client *http.Client, srcs []Source, cfg *config.Config) ([]*File, error) {
	ch := make(chan resolveResult, len(srcs))
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, s := range srcs {
		wg.Add(1)
		go func(s Source) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			files, err := resolveRIBs(ctx, client, s, cfg, cfg.RibsPerSource)
			ch <- resolveResult{src: s, files: files, err: err}
		}(s)
	}
	wg.Wait()
	close(ch)

	var out []*File
	var stale, failed int
	seenURL := map[string]struct{}{}
	maxAge := time.Duration(cfg.FreshnessHours) * time.Hour
	for r := range ch {
		if r.err != nil {
			failed++
			logx.Debug("source %s unavailable: %v", r.src.ID, r.err)
			continue
		}
		used := 0
		for _, f := range r.files {
			if maxAge > 0 && !f.TS.IsZero() && time.Since(f.TS) > maxAge {
				continue
			}
			if _, dup := seenURL[f.URL]; dup {
				logx.Debug("source %s points at an already scheduled archive: %s", r.src.ID, f.URL)
				continue
			}
			seenURL[f.URL] = struct{}{}
			out = append(out, f)
			used++
		}
		if used == 0 {
			stale++
			logx.Debug("source %s skipped: no RIB newer than %dh", r.src.ID, cfg.FreshnessHours)
			continue
		}
		logx.Debug("resolved %-24s %d RIB(s), newest %s", r.src.ID, used, r.files[0].TS.Format(time.RFC3339))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no source resolved (failed=%d stale=%d)", failed, stale)
	}
	logx.Info("sources: %d configured, %d usable (%d skipped as stale, %d failed)", len(srcs), len(uniqueSources(out)), stale, failed)
	return out, nil
}

func uniqueSources(files []*File) map[string]struct{} {
	m := make(map[string]struct{}, len(files))
	for _, f := range files {
		m[f.Source.ID] = struct{}{}
	}
	return m
}
