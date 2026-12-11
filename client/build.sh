#!/usr/bin/env bash
# Baut den Windows-Client (Cross-Compile von Linux/macOS aus möglich).
#
#   ./build.sh                 -> dist/melder.exe (x64) und dist/melder-arm64.exe
#   VERSION=1.2.0 ./build.sh
#   ARCHS=amd64 ./build.sh     -> nur x64
#
# Ergebnis in dist/: EXE(s), install.cmd, uninstall.cmd, SHA256SUMS.
set -euo pipefail
cd "$(dirname "$0")"

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
ARCHS="${ARCHS:-amd64 arm64}"
OUT="${OUT:-dist}"

mkdir -p "$OUT"

# Optional: EXE-Symbol und Versionsinfo einbetten, wenn go-winres installiert
# ist (go install github.com/tc-hib/go-winres@latest). Ohne läuft alles
# genauso, nur zeigt der Explorer das Standardsymbol.
rm -f cmd/melder/rsrc_windows_*.syso
if command -v go-winres >/dev/null 2>&1; then
  mkdir -p winres
  go run ./tools/mkicon -o winres/icon.png
  arch_list="$(echo "$ARCHS" | tr ' ' ',')"
  go-winres simply --icon winres/icon.png --manifest gui \
    --product-name Melder --file-description Melder \
    --arch "$arch_list" --out cmd/melder/rsrc
  echo "Symbol und Versionsinfo eingebettet (go-winres)."
fi

for arch in $ARCHS; do
  name="melder-$arch.exe"
  [ "$arch" = amd64 ] && name="melder.exe"
  echo "Baue $OUT/$name (Version $VERSION) ..."
  CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -H=windowsgui -X main.version=$VERSION" \
    -o "$OUT/$name" ./cmd/melder
done

cp install.cmd uninstall.cmd "$OUT/"
(cd "$OUT" && sha256sum ./*.exe > SHA256SUMS)
rm -f cmd/melder/rsrc_windows_*.syso

ls -l "$OUT"
