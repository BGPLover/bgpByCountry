package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"bgpTableExtratTool/internal/config"
	"bgpTableExtratTool/internal/logx"
)

const (
	toolName    = "bgpTableExtratTool"
	toolVersion = "1.1.0"
)

type extractFlags struct {
	cfgPath   string
	threads   int
	dir       string
	cache     string
	sources   string
	logLevel  string
	match     string
	force     bool
	dryRun    bool
	updates   bool
	noUpdates bool
}

func registerExtractFlags(fs *flag.FlagSet) *extractFlags {
	f := &extractFlags{}
	fs.StringVar(&f.cfgPath, "c", "config.txt", "config file path")
	fs.IntVar(&f.threads, "threads", 0, "worker threads (0 = logical CPUs x 2, overrides config)")
	fs.StringVar(&f.dir, "dir", "", "override output directory")
	fs.StringVar(&f.cache, "cache", "", "override download cache directory")
	fs.StringVar(&f.sources, "sources", "", "override sources, comma separated (e.g. route-views2,rrc00)")
	fs.StringVar(&f.logLevel, "log", "", "override logging level: DEBUG, INFO, NONE")
	fs.StringVar(&f.match, "match", "", "match mode override: path or origin")
	fs.BoolVar(&f.force, "force", false, "re-download archives even when cached")
	fs.BoolVar(&f.dryRun, "dry-run", false, "resolve sources only, download nothing")
	fs.BoolVar(&f.updates, "updates", false, "apply update archives on top of the RIB")
	fs.BoolVar(&f.noUpdates, "no-updates", false, "ignore update archives")
	return f
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `%s %s - extract country prefixes from public BGP data

Usage:
  %s -c config.txt [options]     extract prefixes into the artifact directory
  %s retable [-c config.txt]     recompute both tables from an existing artifact
  %s parse-pch <file.gz>         debug the PCH text snapshot parser
  %s publish [options]           build the comment free release tree
  %s version

Options (extract):
`, toolName, toolVersion, toolName, toolName, toolName, toolName, toolName)
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	registerExtractFlags(fs)
	fs.PrintDefaults()
}

func splitList(s string) []string {
	var out []string
	for _, raw := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '|'
	}) {
		if tok := strings.TrimSpace(raw); tok != "" {
			out = append(out, tok)
		}
	}
	return out
}

func cmdExtract(args []string) int {
	fs := flag.NewFlagSet(toolName, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	f := registerExtractFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, err := config.Load(f.cfgPath)
	if err != nil {
		logx.Error("%v", err)
		return 1
	}
	if f.logLevel != "" {
		cfg.Logging = f.logLevel
	}
	if f.match != "" {
		m := strings.ToLower(f.match)
		if m != "path" && m != "origin" {
			logx.Error("-match must be path or origin")
			return 2
		}
		cfg.MatchMode = m
	}
	logx.SetLevel(cfg.Logging)

	opts := runOptions{
		Force:      f.force,
		DryRun:     f.dryRun,
		DirOvr:     f.dir,
		CacheOvr:   f.cache,
		ThreadsOvr: f.threads,
	}
	if f.sources != "" {
		opts.SourcesOvr = splitList(f.sources)
	}
	if f.updates && f.noUpdates {
		logx.Error("-updates and -no-updates are mutually exclusive")
		return 2
	}
	if f.updates {
		v := true
		opts.UpdatesOvr = &v
	} else if f.noUpdates {
		v := false
		opts.UpdatesOvr = &v
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		logx.Error("interrupted, stopping")
		cancel()
	}()

	if err := runExtraction(ctx, cfg, opts); err != nil {
		logx.Error("%v", err)
		return 1
	}
	return 0
}

func main() {
	logx.SetStart(time.Now())
	if len(os.Args) > 1 && !isFlag(os.Args[1]) {
		switch os.Args[1] {
		case "retable":
			os.Exit(cmdRetable(os.Args[2:]))
		case "parse-pch":
			os.Exit(cmdParsePCH(os.Args[2:]))
		case "publish":
			os.Exit(cmdPublish(os.Args[2:]))
		case "version":
			fmt.Printf("%s %s (%s/%s, %s)\n", toolName, toolVersion, runtime.GOOS, runtime.GOARCH, runtime.Version())
			return
		case "help":
			printUsage()
			return
		default:
			logx.Error("unknown command %q (try help)", os.Args[1])
			os.Exit(2)
		}
	}
	os.Exit(cmdExtract(os.Args[1:]))
}

func isFlag(s string) bool {
	return len(s) > 0 && (s[0] == '-' || s[0] == '/')
}
