package main

import (
	"flag"
	"os"

	"bgpTableExtratTool/internal/logx"
	"bgpTableExtratTool/internal/release"
)

type releaseOptions struct {
	SrcDir       string
	DstDir       string
	ConfigPath   string
	ProjectDir   string
	ArtifactsDir string
	Scripts      []string
	VerifyBuild  bool
}

func cmdPublish(args []string) int {
	fs := flag.NewFlagSet("publish", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	srcDir := fs.String("src", "temp/src", "development source directory")
	dstDir := fs.String("dst", "publicReleases", "release directory")
	cfgPath := fs.String("c", "config.txt", "config file to publish")
	projectDir := fs.String("project", ".", "project root with scripts, README and LICENSE")
	artifactsDir := fs.String("artifacts-dir", "artifacts", "artifact directory to copy")
	verify := fs.Bool("verify", true, "verify that the stripped source builds")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	logx.SetLevel("INFO")
	if err := release.Publish(release.Options{
		SrcDir:       *srcDir,
		DstDir:       *dstDir,
		ConfigPath:   *cfgPath,
		ProjectDir:   *projectDir,
		ArtifactsDir: *artifactsDir,
		VerifyBuild:  *verify,
	}); err != nil {
		logx.Error("%v", err)
		return 1
	}
	return 0
}
