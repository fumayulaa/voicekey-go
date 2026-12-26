#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

DEFAULT_VERSION="$(sed -n 's/^const AppVersion = "\([^"]*\)"/\1/p' "$ROOT/cmd/voicekey/main.go" | head -n1)"
VERSION="${VERSION:-${DEFAULT_VERSION:-1.0.7}}"
OUT_DIR="${OUT_DIR:-$ROOT/dist}"
mkdir -p "$OUT_DIR"

export CGO_ENABLED=0

TARGETS=(
  "darwin/arm64"
  "linux/amd64"
  "windows/amd64"
)

for target in "${TARGETS[@]}"; do
  GOOS="${target%/*}"
  GOARCH="${target#*/}"
  DEST="$OUT_DIR/${GOOS}-${GOARCH}"
  mkdir -p "$DEST"
  EXT=""
  if [[ "$GOOS" == "windows" ]]; then
    EXT=".exe"
  fi
  echo "==> Building voicekey & vkctl for ${GOOS}/${GOARCH} (CGO_ENABLED=0)..."
  GOOS="$GOOS" GOARCH="$GOARCH" go build -trimpath -ldflags="-s -w" -o "$DEST/voicekey${EXT}" ./cmd/voicekey
  GOOS="$GOOS" GOARCH="$GOARCH" go build -trimpath -ldflags="-s -w" -o "$DEST/vkctl${EXT}" ./cmd/vkctl

  ARCHIVE_NAME="voicekey-go_v${VERSION}_${GOOS}_${GOARCH}"
  if [[ "$GOOS" == "windows" ]]; then
    if command -v zip >/dev/null 2>&1; then
      (cd "$DEST" && zip -q "$OUT_DIR/${ARCHIVE_NAME}.zip" "voicekey${EXT}" "vkctl${EXT}")
    else
      (cd "$DEST" && python3 -m zipfile -c "$OUT_DIR/${ARCHIVE_NAME}.zip" "voicekey${EXT}" "vkctl${EXT}")
    fi
  else
    tar -C "$DEST" -czf "$OUT_DIR/${ARCHIVE_NAME}.tar.gz" "voicekey" "vkctl"
  fi
done

echo "==> Building sample WASM ASR plugin (GOOS=wasip1 GOARCH=wasm)..."
mkdir -p "$OUT_DIR/plugins/mock-ws-asr"
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -trimpath -ldflags="-s -w" \
  -o "$OUT_DIR/plugins/mock-ws-asr/plugin.wasm" ./examples/plugins/mock-ws-asr

(
  cd "$OUT_DIR"
  if command -v sha256sum >/dev/null 2>&1; then sha256sum *.tar.gz *.zip plugins/mock-ws-asr/plugin.wasm > SHA256SUMS; else shasum -a 256 *.tar.gz *.zip plugins/mock-ws-asr/plugin.wasm > SHA256SUMS; fi
)
echo "==> Done! Artifacts and SHA256SUMS written to $OUT_DIR"
