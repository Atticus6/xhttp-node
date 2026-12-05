#!/bin/sh
#
# 本地构建 Linux Release 产物。
# 用法: ./scripts/build-release.sh v0.1.0
#
set -eu
VERSION="${1:-dev}"
OUT="${OUT:-dist}"
mkdir -p "$OUT/release"
rm -f "$OUT"/xhttp-node "$OUT/release"/*.tar.gz "$OUT/release/SHA256SUMS"

build() {
  label="$1"; goarch="$2"; goarm="$3"
  work="$(mktemp -d)"
  trap 'rm -rf "$work"' EXIT INT TERM
  echo "build linux/$label..."
  export CGO_ENABLED=0 GOOS=linux GOARCH="$goarch"
  if [ -n "$goarm" ]; then export GOARM="$goarm"; else unset GOARM; fi
  go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$work/xhttp-node" ./cmd/xhttp-node
  cp README.md LICENSE SECURITY.md install.sh "$work/"
  tar -C "$work" -czf "$OUT/release/xhttp-node_linux_${label}.tar.gz" .
  rm -rf "$work"
}

build amd64 amd64 ""
build arm64 arm64 ""
build armv7 arm 7
build 386 386 ""
build riscv64 riscv64 ""
build loong64 loong64 ""

cd "$OUT/release"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum *.tar.gz > SHA256SUMS
elif command -v shasum >/dev/null 2>&1; then
  shasum -a 256 *.tar.gz > SHA256SUMS
else
  echo "缺少 sha256sum/shasum" >&2
  exit 1
fi
ls -lh
