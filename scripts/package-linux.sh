#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

VERSION="${VERSION:-1.0.3}"
OUT_DIR="${OUT_DIR:-$ROOT/dist}"

for ARCH in amd64 arm64; do
  BIN_DIR="$OUT_DIR/linux-${ARCH}"
  if [[ ! -f "$BIN_DIR/voicekey" ]]; then
    CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/voicekey" ./cmd/voicekey
    CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/vkctl" ./cmd/vkctl
  fi

  PKG_ROOT="$(mktemp -d)"
  mkdir -p "$PKG_ROOT/DEBIAN" \
           "$PKG_ROOT/usr/bin" \
           "$PKG_ROOT/usr/share/applications" \
           "$PKG_ROOT/usr/share/icons/hicolor/128x128/apps"

  cp "$BIN_DIR/voicekey" "$PKG_ROOT/usr/bin/voicekey"
  cp "$BIN_DIR/vkctl" "$PKG_ROOT/usr/bin/vkctl"
  chmod 0755 "$PKG_ROOT/usr/bin/voicekey" "$PKG_ROOT/usr/bin/vkctl"
  cp "$ROOT/assets/icons/128x128.png" "$PKG_ROOT/usr/share/icons/hicolor/128x128/apps/voicekey.png"

  cat > "$PKG_ROOT/usr/share/applications/voicekey.desktop" <<EOF
[Desktop Entry]
Name=VoiceKey
Comment=Pure-Go Low-Latency Push-to-Talk Voice Input & WASM ASR Plugin Host
Exec=/usr/bin/voicekey %u
Icon=voicekey
Terminal=false
Type=Application
Categories=Utility;AudioVideo;Accessibility;
MimeType=x-scheme-handler/voicekey;
StartupNotify=false
EOF

  cat > "$PKG_ROOT/DEBIAN/control" <<EOF
Package: voicekey
Version: ${VERSION}
Section: utils
Priority: optional
Architecture: ${ARCH}
Depends: libgtk-4-1 (>= 4.14)
Recommends: libwebkitgtk-6.0-4, libpulse0, wtype | ydotool, wl-clipboard
Maintainer: VoiceKey Maintainers <noreply@github.com>
Description: Pure-Go cross-platform push-to-talk voice input built on MyGo 1.0
 Zero-CGO native desktop voice dictation supporting 9 built-in cloud ASR
 channels, Jev multi-channel smart arbitrator, failover routing groups,
 and sandboxed wazero WASM ASR provider plugins.
EOF

  DEB_OUT="$OUT_DIR/voicekey_${VERSION}_${ARCH}.deb"
  dpkg-deb --build --root-owner-group "$PKG_ROOT" "$DEB_OUT"
  rm -rf "$PKG_ROOT"
  echo "==> Built Debian package: $DEB_OUT"
done
