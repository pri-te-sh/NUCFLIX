#!/usr/bin/env bash
# Builds the NucFlix web app into webui/ (embedded in the program) and the Windows programs into dist/.
#   ./build.sh            web app + Windows amd64/arm64 exes
#   ./build.sh --no-web   exes only (embeds whatever is in webui/)
set -euo pipefail
cd "$(dirname "$0")"
if [[ "${1:-}" != "--no-web" ]]; then
  (cd ../../web && npm ci --no-audit --no-fund && npm run build)
  find webui -mindepth 1 ! -name README.txt -exec rm -rf {} +
  cp -R ../../web/dist/. webui/
fi
go vet ./...
go test -race ./...
for arch in amd64 arm64; do
  out=dist/iptv-proxy.exe
  [[ $arch == arm64 ]] && out=dist/iptv-proxy-arm64.exe
  GOOS=windows GOARCH=$arch CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$out" .
done
ls -la dist/*.exe
