package release

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"bgpTableExtratTool/internal/logx"
)

const Workflow = `name: update-tables

on:
  schedule:
    - cron: "*/30 * * * *"
  workflow_dispatch:

permissions:
  contents: write

concurrency:
  group: update-tables
  cancel-in-progress: false

jobs:
  update:
    runs-on: ubuntu-latest
    timeout-minutes: 180
    steps:
      - name: Prepare git
        run: |
          if git init -q --object-format=sha256 /tmp/probe-sha256 2>/dev/null; then
            echo "system git supports sha256"
            rm -rf /tmp/probe-sha256
            exit 0
          fi
          echo "system git is sha1 only, building a sha256 capable git"
          sudo apt-get update -qq
          sudo apt-get install -y -qq build-essential libssl-dev libcurl4-openssl-dev libexpat1-dev gettext zlib1g-dev curl
          rm -rf /tmp/git-src /tmp/git-src.tar.gz && mkdir -p /tmp/git-src
          fetched=no
          for candidate in "https://www.kernel.org/pub/software/scm/git/git-2.47.1.tar.gz" "https://github.com/git/git/archive/refs/tags/v2.47.1.tar.gz"; do
            if curl -fsSL --retry 3 "$candidate" -o /tmp/git-src.tar.gz; then
              fetched=yes
              break
            fi
          done
          test "$fetched" = "yes"
          tar -xzf /tmp/git-src.tar.gz -C /tmp/git-src --strip-components=1
          make -C /tmp/git-src -j"$(nproc)" NO_GETTEXT=1 NO_TCLTK=1 prefix=/usr/local all > /tmp/git-build.log 2>&1 || { tail -40 /tmp/git-build.log; exit 1; }
          sudo make -C /tmp/git-src NO_GETTEXT=1 NO_TCLTK=1 prefix=/usr/local install >> /tmp/git-build.log 2>&1 || { tail -40 /tmp/git-build.log; exit 1; }
          hash -r
          rm -rf /tmp/probe-sha256
          git init -q --object-format=sha256 /tmp/probe-sha256
          rm -rf /tmp/probe-sha256
          git --version

      - name: Checkout
        uses: actions/checkout@v4
        with:
          ref: ${{ github.ref }}
          fetch-depth: 1

      - name: Set up Go
        uses: actions/setup-go@v5
        with:
          go-version-file: src/go.mod
          cache: false

      - name: Build
        run: |
          cd src
          CGO_ENABLED=0 go build -trimpath -o /tmp/bgpTableExtratTool ./cmd/bgpTableExtratTool

      - name: Extract
        run: |
          /tmp/bgpTableExtratTool -c config.txt -cache /tmp/bgp-cache -log INFO

      - name: Commit
        run: |
          git config user.name "github-actions[bot]"
          git config user.email "41898282+github-actions[bot]@users.noreply.github.com"
          git checkout -B "$GITHUB_REF_NAME"
          git add artifacts
          if git diff --cached --quiet; then
            echo "artifacts unchanged"
            exit 0
          fi
          git commit -m "update artifacts $(date -u +%Y-%m-%dT%H:%MZ)"
          git pull --rebase --autostash origin "$GITHUB_REF_NAME"
          git push origin "HEAD:$GITHUB_REF_NAME"
`

type Options struct {
	SrcDir       string
	DstDir       string
	ConfigPath   string
	ArtifactsDir string
	ProjectDir   string
	VerifyBuild  bool
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func copyTree(srcDir, dstDir string) error {
	return filepath.Walk(srcDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dstDir, 0o755)
		}
		dst := filepath.Join(dstDir, rel)
		if info.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		return copyFile(p, dst)
	})
}

func publishConfig(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return WriteFile(dst, StripConfig(data))
}

func WriteFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func Publish(o Options) error {
	srcDir, err := filepath.Abs(o.SrcDir)
	if err != nil {
		return err
	}
	dstDir, err := filepath.Abs(o.DstDir)
	if err != nil {
		return err
	}
	projectDir, err := filepath.Abs(o.ProjectDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	logx.Info("release: %s -> %s", srcDir, dstDir)

	if err := StripTree(srcDir, filepath.Join(dstDir, "src")); err != nil {
		return fmt.Errorf("strip source: %w", err)
	}
	if o.ConfigPath != "" {
		if err := publishConfig(o.ConfigPath, filepath.Join(dstDir, "config.txt")); err != nil {
			return fmt.Errorf("publish config: %w", err)
		}
	}
	if err := WriteFile(filepath.Join(dstDir, "extract.sh"), []byte(ExtractSh)); err != nil {
		return fmt.Errorf("publish extract.sh: %w", err)
	}
	if err := WriteFile(filepath.Join(dstDir, "extract.bat"), toCRLF([]byte(ExtractBat))); err != nil {
		return fmt.Errorf("publish extract.bat: %w", err)
	}
	licenseSrc := filepath.Join(projectDir, "LICENSE")
	if _, err := os.Stat(licenseSrc); err == nil {
		if err := copyFile(licenseSrc, filepath.Join(dstDir, "LICENSE")); err != nil {
			return fmt.Errorf("publish LICENSE: %w", err)
		}
	}
	if err := WriteFile(filepath.Join(dstDir, ".github", "workflows", "update-tables.yml"), []byte(Workflow)); err != nil {
		return fmt.Errorf("publish workflow: %w", err)
	}
	if err := publishReadme(projectDir, dstDir); err != nil {
		return err
	}
	if o.ArtifactsDir != "" {
		if st, err := os.Stat(o.ArtifactsDir); err == nil && st.IsDir() {
			if err := copyTree(o.ArtifactsDir, filepath.Join(dstDir, "artifacts")); err != nil {
				return fmt.Errorf("publish artifacts: %w", err)
			}
		} else {
			logx.Info("release: no artifacts directory yet, skipped")
		}
	}
	cleanup(dstDir)
	if o.VerifyBuild {
		if err := verifyBuild(dstDir, projectDir); err != nil {
			return err
		}
	}
	if err := VerifyNoComments(dstDir); err != nil {
		return err
	}
	logx.Info("release complete: %s", dstDir)
	return nil
}

func publishReadme(projectDir, dstDir string) error {
	master := filepath.Join(dstDir, "README_release.md")
	if _, err := os.Stat(master); errors.Is(err, os.ErrNotExist) {
		src := filepath.Join(projectDir, "README.md")
		if _, err := os.Stat(src); err != nil {
			return fmt.Errorf("readme: neither %s nor %s exists", master, src)
		}
		if err := copyFile(src, master); err != nil {
			return fmt.Errorf("seed README_release.md: %w", err)
		}
		logx.Info("release: README_release.md seeded from %s", src)
	}
	data, err := os.ReadFile(master)
	if err != nil {
		return fmt.Errorf("read README_release.md: %w", err)
	}
	if err := WriteFile(filepath.Join(dstDir, "README.md"), data); err != nil {
		return fmt.Errorf("write README.md: %w", err)
	}
	return nil
}

func cleanup(dstDir string) {
	for _, rel := range []string{"temp", ".gitignore", "build"} {
		p := filepath.Join(dstDir, rel)
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			_ = os.RemoveAll(p)
			logx.Debug("release: removed %s/", rel)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(dstDir, "*.part"))
	for _, m := range matches {
		_ = os.Remove(m)
	}
	if st, err := os.Stat(filepath.Join(dstDir, ".gitignore")); err == nil && !st.IsDir() {
		_ = os.Remove(filepath.Join(dstDir, ".gitignore"))
		logx.Debug("release: removed .gitignore")
	}
}

func verifyBuild(dstDir, projectDir string) error {
	goBin, err := exec.LookPath("go")
	if err != nil {
		logx.Info("release: go toolchain not found, build verification skipped")
		return nil
	}
	work := filepath.Join(projectDir, "temp", "release-build")
	cache := filepath.Join(work, "cache")
	tmp := filepath.Join(work, "tmp")
	for _, d := range []string{cache, tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	defer os.RemoveAll(work)
	out := filepath.Join(work, "bgpTableExtratTool")
	cmd := exec.Command(goBin, "build", "-trimpath", "-o", out, "./cmd/bgpTableExtratTool")
	cmd.Dir = filepath.Join(dstDir, "src")
	cmd.Env = append(os.Environ(),
		"CGO_ENABLED=0",
		"GOCACHE="+cache,
		"GOTMPDIR="+tmp,
		"GOFLAGS=",
	)
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("released source does not build: %v\n%s", err, string(b))
	}
	logx.Info("release: stripped source compiles cleanly")
	return nil
}

func VerifyNoComments(dstDir string) error {
	var problems []string
	err := filepath.Walk(dstDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == "artifacts" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dstDir, p)
		if err != nil {
			return err
		}
		base := filepath.Base(rel)
		if base == "LICENSE" || base == "README.md" || base == "README_release.md" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		switch strings.ToLower(filepath.Ext(rel)) {
		case ".go":
			if !bytesEqual(StripGo(data), data) {
				problems = append(problems, rel+" still contains comments")
			}
		case ".sh", ".bat", ".cmd":
			normalized := []byte(strings.ReplaceAll(string(data), "\r\n", "\n"))
			if !bytesEqual(StripScript(data, rel), normalized) {
				problems = append(problems, rel+" still contains comments")
			}
		case ".yml", ".yaml":
			for i, line := range strings.Split(string(data), "\n") {
				if strings.Contains(line, "#") {
					problems = append(problems, fmt.Sprintf("%s:%d still contains a comment", rel, i+1))
					break
				}
				if strings.Contains(line, "runner.") {
					problems = append(problems, fmt.Sprintf("%s:%d uses the runner context, which is not available in every scope", rel, i+1))
					break
				}
			}
		case ".txt":
			if base == "config.txt" {
				if !bytesEqual(StripConfig(data), data) {
					problems = append(problems, rel+" still contains comments")
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("release contains comments or hints: %s", strings.Join(problems, "; "))
	}
	logx.Info("release: comment free check passed")
	return nil
}

func toCRLF(data []byte) []byte {
	lf := strings.ReplaceAll(string(data), "\r\n", "\n")
	return []byte(strings.ReplaceAll(lf, "\n", "\r\n"))
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
