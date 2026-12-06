package logx

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

type Level int

const (
	LevelNone Level = iota
	LevelInfo
	LevelDebug
)

var (
	mu     sync.Mutex
	level  = LevelInfo
	start  = time.Now()
	stdout = os.Stdout
)

func ParseLevel(s string) Level {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "NONE", "OFF", "QUIET", "ERROR":
		return LevelNone
	case "DEBUG", "TRACE", "VERBOSE":
		return LevelDebug
	default:
		return LevelInfo
	}
}

func SetLevel(s string) {
	mu.Lock()
	level = ParseLevel(s)
	mu.Unlock()
}

func SetStart(t time.Time) {
	mu.Lock()
	start = t
	mu.Unlock()
}

func emit(tag, msg string) {
	mu.Lock()
	defer mu.Unlock()
	elapsed := time.Since(start).Seconds()
	_, _ = stdout.WriteString(fmt.Sprintf("[%7.2fs] %s %s\n", elapsed, tag, msg))
}

func Info(format string, a ...any) {
	mu.Lock()
	enabled := level >= LevelInfo
	mu.Unlock()
	if enabled {
		emit("INFO ", fmt.Sprintf(format, a...))
	}
}

func Debug(format string, a ...any) {
	mu.Lock()
	enabled := level >= LevelDebug
	mu.Unlock()
	if enabled {
		emit("DEBUG", fmt.Sprintf(format, a...))
	}
}

func Error(format string, a ...any) {
	mu.Lock()
	defer mu.Unlock()
	_, _ = stdout.WriteString(fmt.Sprintf("ERROR %s\n", fmt.Sprintf(format, a...)))
}

func HumanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
