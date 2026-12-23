#!/usr/bin/env bash
# Baut LaserUpload.exe. Läuft auf Linux, Mac und Windows (Git Bash).
set -euo pipefail
cd "$(dirname "$0")"
v="$(tr -d '[:space:]' < VERSION)"
go run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64 --product-version "$v" --file-version "$v"
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -tags desktop,production \
  -ldflags "-s -w -H windowsgui -X main.version=$v" -o LaserUpload.exe .
