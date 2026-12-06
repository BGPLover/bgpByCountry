package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"bgpTableExtratTool/internal/logx"
)

type Group struct {
	ID      string
	Name    string
	ASNs    []uint32
	Remarks []string
	Bit     uint64
}

type Config struct {
	Path string
	Base string

	Directory string
	Logging   string
	Nftables  bool
	Threads   int
	Sources   []string

	Updates    bool
	MaxUpdates int

	CacheDir  string
	KeepCache bool

	TimeoutSec     int
	Retries        int
	IdleTimeoutSec int
	FileTimeoutSec int

	DownloadThreads int
	FeedThreads     int
	FreshnessHours  int
	RibsPerSource   int
	MinAgeMinutes   int
	PchPops         int
	PchSeed         int64

	MatchMode string
	VagueMax4 int
	VagueMax6 int
	MinPlen4  int
	MinPlen6  int

	Groups      []*Group
	sectionSeen map[string]bool
}

func Default() *Config {
	return &Config{
		Directory:       "artifacts",
		Logging:         "INFO",
		Nftables:        true,
		Sources:         []string{"routeviews", "ris", "pch"},
		MaxUpdates:      8,
		CacheDir:        filepath.Join("temp", "cache"),
		KeepCache:       true,
		TimeoutSec:      900,
		Retries:         3,
		IdleTimeoutSec:  60,
		FileTimeoutSec:  600,
		DownloadThreads: 8,
		FreshnessHours:  24,
		RibsPerSource:   1,
		MinAgeMinutes:   20,
		PchPops:         4,
		MatchMode:       "path",
		VagueMax4:       16,
		VagueMax6:       32,
		MinPlen4:        0,
		MinPlen6:        0,
		sectionSeen:     map[string]bool{},
	}
}

func stripInlineComment(line string) string {
	for i := 0; i < len(line); i++ {
		if line[i] == '#' {
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[:i]
			}
		}
	}
	return line
}

func parseASNList(s string) ([]uint32, error) {
	var out []uint32
	for _, raw := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == ';' || r == '|'
	}) {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		tok = strings.TrimPrefix(strings.ToUpper(tok), "AS")
		n, err := strconv.ParseUint(tok, 10, 32)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("invalid ASN %q", raw)
		}
		out = append(out, uint32(n))
	}
	return out, nil
}

func parseBool(s string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "enabled", "true", "yes", "on", "1", "enable":
		return true
	case "disabled", "false", "no", "off", "0", "disable":
		return false
	}
	return def
}

func parseList(s string) []string {
	var out []string
	for _, raw := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '|'
	}) {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		out = append(out, tok)
	}
	return out
}

func Load(path string) (*Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	fh, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	defer fh.Close()

	cfg := Default()
	cfg.Path = abs
	cfg.Base = filepath.Dir(abs)

	var (
		section = "global"
		current *Group
		warns   []string
	)
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimPrefix(sc.Text(), "\ufeff")
		line = strings.TrimSpace(stripInlineComment(line))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			end := strings.Index(line, "]")
			if end < 0 {
				return nil, fmt.Errorf("%s:%d: unterminated section header", filepath.Base(abs), lineNo)
			}
			name := strings.TrimSpace(line[1:end])
			if name == "" {
				return nil, fmt.Errorf("%s:%d: empty section name", filepath.Base(abs), lineNo)
			}
			section = name
			if !strings.EqualFold(name, "global") {
				id := strings.ToLower(name)
				if cfg.sectionSeen[id] {
					return nil, fmt.Errorf("%s:%d: duplicate section [%s]", filepath.Base(abs), lineNo, name)
				}
				cfg.sectionSeen[id] = true
				current = &Group{ID: id}
				cfg.Groups = append(cfg.Groups, current)
			} else {
				current = nil
			}
			continue
		}

		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected Key=Value, got %q", filepath.Base(abs), lineNo, line)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)

		if strings.EqualFold(section, "global") {
			into := func(dst *int, max int) {
				if n, err := strconv.Atoi(val); err == nil && n >= 0 && (max <= 0 || n <= max) {
					*dst = n
				}
			}
			switch strings.ToLower(key) {
			case "directory":
				cfg.Directory = val
			case "logging":
				cfg.Logging = val
			case "nftables":
				cfg.Nftables = parseBool(val, true)
			case "threads":
				into(&cfg.Threads, 0)
			case "sources":
				if s := parseList(val); len(s) > 0 {
					cfg.Sources = s
				}
			case "downloadthreads":
				into(&cfg.DownloadThreads, 0)
			case "feedthreads":
				into(&cfg.FeedThreads, 0)
			case "freshnesshours":
				into(&cfg.FreshnessHours, 0)
			case "ribspersource":
				into(&cfg.RibsPerSource, 0)
			case "minageminutes":
				into(&cfg.MinAgeMinutes, 0)
			case "pchpops":
				into(&cfg.PchPops, 0)
			case "pchseed":
				if n, err := strconv.ParseInt(val, 10, 64); err == nil {
					cfg.PchSeed = n
				}
			case "matchmode":
				m := strings.ToLower(val)
				if m != "path" && m != "origin" {
					return nil, fmt.Errorf("%s:%d: MatchMode must be path or origin", filepath.Base(abs), lineNo)
				}
				cfg.MatchMode = m
			case "updates":
				cfg.Updates = parseBool(val, false)
			case "maxupdates":
				into(&cfg.MaxUpdates, 0)
			case "cachedir":
				cfg.CacheDir = val
			case "keepcache":
				cfg.KeepCache = parseBool(val, true)
			case "timeout":
				into(&cfg.TimeoutSec, 0)
			case "idletimeout":
				into(&cfg.IdleTimeoutSec, 0)
			case "filetimeout":
				into(&cfg.FileTimeoutSec, 0)
			case "retries":
				into(&cfg.Retries, 0)
			case "vaguemaxipv4":
				into(&cfg.VagueMax4, 32)
			case "vaguemaxipv6":
				into(&cfg.VagueMax6, 128)
			case "minplenipv4":
				into(&cfg.MinPlen4, 32)
			case "minplenipv6":
				into(&cfg.MinPlen6, 128)
			default:
				warns = append(warns, fmt.Sprintf("line %d: unknown [Global] key %q ignored", lineNo, key))
			}
			continue
		}

		if current == nil {
			continue
		}
		switch strings.ToLower(key) {
		case "name":
			current.Name = val
		case "asn":
			asns, err := parseASNList(val)
			if err != nil {
				return nil, fmt.Errorf("%s:%d: [%s] %v", filepath.Base(abs), lineNo, section, err)
			}
			current.ASNs = asns
		case "remarksasn":
			current.Remarks = parseList(val)
		default:
			warns = append(warns, fmt.Sprintf("line %d: unknown [%s] key %q ignored", lineNo, section, key))
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	for _, w := range warns {
		logx.Debug("config: %s", w)
	}

	if len(cfg.Groups) == 0 {
		return nil, fmt.Errorf("config %s: no group section found (expected e.g. [CN])", filepath.Base(abs))
	}
	if len(cfg.Groups) > 64 {
		return nil, fmt.Errorf("config %s: at most 64 groups are supported", filepath.Base(abs))
	}
	for i, g := range cfg.Groups {
		if len(g.ASNs) == 0 {
			return nil, fmt.Errorf("config %s: group [%s] has no ASN=", filepath.Base(abs), strings.ToUpper(g.ID))
		}
		if g.Name == "" {
			g.Name = strings.ToUpper(g.ID)
		}
		g.Bit = uint64(1) << uint(i)
	}
	cfg.Directory = resolve(cfg.Base, cfg.Directory)
	cfg.CacheDir = resolve(cfg.Base, cfg.CacheDir)
	return cfg, nil
}

func resolve(base, p string) string {
	if p == "" {
		return base
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(base, p))
}

func (c *Config) EffThreads() int {
	if c.Threads > 0 {
		return c.Threads
	}
	n := runtime.NumCPU() * 2
	if n < 2 {
		n = 2
	}
	return n
}

func (c *Config) EffFeedThreads() int {
	if c.FeedThreads > 0 {
		return c.FeedThreads
	}
	n := runtime.NumCPU()
	if n < 2 {
		n = 2
	}
	if n > 32 {
		n = 32
	}
	return n
}

func (c *Config) GroupsSummary() string {
	parts := make([]string, 0, len(c.Groups))
	for _, g := range c.Groups {
		parts = append(parts, fmt.Sprintf("%s(%d ASN)", strings.ToUpper(g.ID), len(g.ASNs)))
	}
	return strings.Join(parts, ", ")
}
