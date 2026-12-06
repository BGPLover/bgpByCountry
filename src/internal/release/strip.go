package release

import (
	"bytes"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"strings"
)

func StripGo(src []byte) []byte {
	out := make([]byte, 0, len(src))
	i := 0
	lineStart := true
	for i < len(src) {
		c := src[i]
		switch {
		case c == '\n':
			out = append(out, c)
			i++
			lineStart = true
		case c == ' ' || c == '\t' || c == '\r':
			out = append(out, c)
			i++
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			end := i + 2
			for end < len(src) && src[end] != '\n' {
				end++
			}
			body := string(src[i:end])
			directive := strings.HasPrefix(body, "//go:") || strings.HasPrefix(body, "// +build")
			switch {
			case directive:
				out = append(out, src[i:end]...)
				i = end
			case lineStart:
				i = end
				if i < len(src) && src[i] == '\n' {
					i++
				}
				trimTrailingSpaces(&out)
			default:
				trimTrailingSpaces(&out)
				i = end
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			rel := bytes.Index(src[i+2:], []byte("*/"))
			if rel < 0 {
				i = len(src)
				break
			}
			end := i + 2 + rel + 2
			if lineStart {
				trimTrailingSpaces(&out)
				i = end
				if i < len(src) && src[i] == '\n' {
					i++
				} else {
					out = append(out, '\n')
				}
			} else {
				nl := bytes.Count(src[i:end], []byte("\n"))
				i = end
				for k := 0; k < nl; k++ {
					out = append(out, '\n')
				}
			}
		case c == '"' || c == '\'' || c == '`':
			quote := c
			out = append(out, c)
			i++
			for i < len(src) {
				ch := src[i]
				out = append(out, ch)
				i++
				if quote == '`' {
					if ch == '`' {
						break
					}
					continue
				}
				if ch == '\\' && i < len(src) {
					out = append(out, src[i])
					i++
					continue
				}
				if ch == quote {
					break
				}
			}
			lineStart = false
		default:
			out = append(out, c)
			i++
			lineStart = false
		}
	}
	return CollapseBlankLines(out)
}

func trimTrailingSpaces(b *[]byte) {
	s := *b
	for len(s) > 0 {
		last := s[len(s)-1]
		if last == ' ' || last == '\t' || last == '\r' {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	*b = s
}

func CollapseBlankLines(src []byte) []byte {
	lines := strings.Split(string(src), "\n")
	out := make([]string, 0, len(lines))
	blank := 0
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return []byte(strings.Join(out, "\n"))
}

func StripScript(src []byte, name string) []byte {
	lines := strings.Split(string(src), "\n")
	out := make([]string, 0, len(lines))
	lower := strings.ToLower(name)
	bat := strings.HasSuffix(lower, ".bat") || strings.HasSuffix(lower, ".cmd")
	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if idx == 0 && strings.HasPrefix(trimmed, "#!") {
			out = append(out, line)
			continue
		}
		if bat {
			l := strings.ToLower(trimmed)
			if strings.HasPrefix(l, "rem ") || l == "rem" || strings.HasPrefix(trimmed, "::") {
				continue
			}
		} else if strings.HasPrefix(trimmed, "#") {
			continue
		}
		out = append(out, strings.TrimRight(line, " \t\r"))
	}
	return CollapseBlankLines([]byte(strings.Join(out, "\n")))
}

func StripConfig(src []byte) []byte {
	lines := strings.Split(string(src), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		cut := len(line)
		for i := 0; i < len(line); i++ {
			if line[i] == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
				cut = i
				break
			}
		}
		out = append(out, strings.TrimRight(line[:cut], " \t\r"))
	}
	return CollapseBlankLines([]byte(strings.Join(out, "\n")))
}

func StripTree(srcDir, dstDir string) error {
	files, err := collectSourceFiles(srcDir)
	if err != nil {
		return err
	}
	for _, rel := range files {
		in := filepath.Join(srcDir, rel)
		out := filepath.Join(dstDir, rel)
		data, err := os.ReadFile(in)
		if err != nil {
			return err
		}
		var stripped []byte
		switch strings.ToLower(filepath.Ext(rel)) {
		case ".go":
			formatted, err := format.Source(StripGo(data))
			if err != nil {
				return fmt.Errorf("%s: stripped source is not valid Go: %w", rel, err)
			}
			stripped = formatted
		case ".sh", ".bat", ".cmd":
			stripped = StripScript(data, rel)
		default:
			stripped = data
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(out, stripped, 0o644); err != nil {
			return err
		}
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(srcDir, name))
		if err != nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(dstDir, name), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func collectSourceFiles(root string) ([]string, error) {
	var out []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			switch info.Name() {
			case "cache", "probe", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".go", ".sh", ".bat", ".cmd":
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			out = append(out, rel)
		}
		return nil
	})
	return out, err
}
