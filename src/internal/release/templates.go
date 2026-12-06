package release

const ExtractSh = `#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

export CGO_ENABLED=0
BIN="${TMPDIR:-/tmp}/bgpTableExtratTool"

if [ ! -x "$BIN" ]; then
  ( cd src && go build -trimpath -o "$BIN" ./cmd/bgpTableExtratTool )
fi

"$BIN" -c config.txt "$@"

cp README_release.md README.md
`

const ExtractBat = `@echo off
setlocal
cd /d "%~dp0"

set "CGO_ENABLED=0"
set "BIN=%TEMP%\bgpTableExtratTool.exe"

if exist "%BIN%" goto run
pushd src
go build -trimpath -o "%BIN%" ./cmd/bgpTableExtratTool
if errorlevel 1 goto buildfail
popd
goto run

:buildfail
popd
exit /b 1

:run
"%BIN%" -c config.txt %*
if errorlevel 1 exit /b 1
copy /y README_release.md README.md >nul
exit /b 0
`
