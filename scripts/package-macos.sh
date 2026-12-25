#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

VERSION="${VERSION:-1.0.4}"
BUNDLE_ID="${BUNDLE_ID:-local.ccds.voicekey}"
OUT_DIR="${OUT_DIR:-$ROOT/dist}"
APP_DIR="$OUT_DIR/VoiceKey.app"
DMG_PATH="$OUT_DIR/VoiceKey_${VERSION}_macos.dmg"

mkdir -p "$OUT_DIR"
rm -rf "$APP_DIR"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"

echo "==> Building universal/native macOS binaries (CGO_ENABLED=0)..."
export CGO_ENABLED=0
LIPO_BIN=""
if command -v lipo >/dev/null 2>&1; then
  LIPO_BIN="lipo"
elif command -v llvm-lipo >/dev/null 2>&1; then
  LIPO_BIN="llvm-lipo"
elif command -v llvm-lipo-18 >/dev/null 2>&1; then
  LIPO_BIN="llvm-lipo-18"
fi

if [[ -n "$LIPO_BIN" ]]; then
  GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o "$OUT_DIR/voicekey-arm64" ./cmd/voicekey
  GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$OUT_DIR/voicekey-amd64" ./cmd/voicekey
  "$LIPO_BIN" -create -output "$APP_DIR/Contents/MacOS/VoiceKey" "$OUT_DIR/voicekey-arm64" "$OUT_DIR/voicekey-amd64"
  rm -f "$OUT_DIR/voicekey-arm64" "$OUT_DIR/voicekey-amd64"

  GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o "$OUT_DIR/vkctl-arm64" ./cmd/vkctl
  GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$OUT_DIR/vkctl-amd64" ./cmd/vkctl
  "$LIPO_BIN" -create -output "$APP_DIR/Contents/MacOS/vkctl" "$OUT_DIR/vkctl-arm64" "$OUT_DIR/vkctl-amd64"
  rm -f "$OUT_DIR/vkctl-arm64" "$OUT_DIR/vkctl-amd64"
else
  GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o "$APP_DIR/Contents/MacOS/VoiceKey" ./cmd/voicekey
  GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o "$APP_DIR/Contents/MacOS/vkctl" ./cmd/vkctl
fi
chmod +x "$APP_DIR/Contents/MacOS/VoiceKey" "$APP_DIR/Contents/MacOS/vkctl"

cp -f "$ROOT/assets/icons/icon.icns" "$APP_DIR/Contents/Resources/icon.icns"

cat > "$APP_DIR/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key>
  <string>VoiceKey</string>
  <key>CFBundleDisplayName</key>
  <string>VoiceKey</string>
  <key>CFBundleIdentifier</key>
  <string>${BUNDLE_ID}</string>
  <key>CFBundleVersion</key>
  <string>${VERSION}</string>
  <key>CFBundleShortVersionString</key>
  <string>${VERSION}</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleExecutable</key>
  <string>VoiceKey</string>
  <key>CFBundleIconFile</key>
  <string>icon.icns</string>
  <key>LSMinimumSystemVersion</key>
  <string>13.0</string>
  <key>LSUIElement</key>
  <true/>
  <key>NSHighResolutionCapable</key>
  <true/>
  <key>NSMicrophoneUsageDescription</key>
  <string>VoiceKey 需要使用麦克风进行实时语音转写与听写输入。</string>
  <key>CFBundleURLTypes</key>
  <array>
    <dict>
      <key>CFBundleURLName</key>
      <string>${BUNDLE_ID}.deeplink</string>
      <key>CFBundleURLSchemes</key>
      <array>
        <string>voicekey</string>
      </array>
    </dict>
  </array>
</dict>
</plist>
EOF

# Sign VoiceKey.app: prefer macOS persistent local certificate ccds-local-sign without -v so TCC grants persist across rebuilds;
# on Linux cross-build hosts, use rcodesign if present (Go's Mach-O linker already embeds valid slice ad-hoc LC_CODE_SIGNATURE).
if command -v codesign >/dev/null 2>&1; then
  CERT="${SIGN_IDENTITY:-ccds-local-sign}"
  if ! security find-identity -p codesigning 2>/dev/null | grep -q "\"$CERT\"\|$CERT"; then
    CERT="-"
  fi
  echo "==> Signing VoiceKey.app with identity: $CERT"
  codesign --force -s "$CERT" "$APP_DIR/Contents/MacOS/vkctl" 2>/dev/null || codesign --force -s - "$APP_DIR/Contents/MacOS/vkctl"
  if [[ "$CERT" != "-" ]]; then
    if ! codesign --force --deep -s "$CERT" "$APP_DIR" 2>/dev/null; then
      echo "WARN: login.keychain-db locked in non-interactive session; falling back to ad-hoc signature. Run './scripts/package-macos.sh' in local macOS Terminal once to apply persistent ccds-local-sign."
      codesign --force --deep -s - "$APP_DIR"
    fi
  else
    codesign --force --deep -s - "$APP_DIR"
  fi
  codesign --verify --deep --strict "$APP_DIR"
elif command -v rcodesign >/dev/null 2>&1; then
  echo "==> Signing VoiceKey.app bundle via rcodesign (ad-hoc)..."
  rcodesign sign "$APP_DIR/Contents/MacOS/vkctl"
  rcodesign sign "$APP_DIR"
fi

if command -v hdiutil >/dev/null 2>&1; then
  echo "==> Creating UDZO DMG via hdiutil at $DMG_PATH..."
  STAGE_DIR="$(mktemp -d)"
  cp -R "$APP_DIR" "$STAGE_DIR/VoiceKey.app"
  ln -s /Applications "$STAGE_DIR/Applications"
  rm -f "$DMG_PATH"
  hdiutil create -volname "VoiceKey" -srcfolder "$STAGE_DIR" -ov -format UDZO "$DMG_PATH"
  rm -rf "$STAGE_DIR"
elif command -v genisoimage >/dev/null 2>&1; then
  echo "==> Creating Apple hybrid DMG via genisoimage at $DMG_PATH..."
  STAGE_DIR="$(mktemp -d)"
  cp -R "$APP_DIR" "$STAGE_DIR/VoiceKey.app"
  ln -s /Applications "$STAGE_DIR/Applications"
  rm -f "$DMG_PATH"
  genisoimage -V "VoiceKey" -D -R -apple -no-pad -o "$DMG_PATH" "$STAGE_DIR"
  rm -rf "$STAGE_DIR"
fi

echo "==> macOS bundle ready: $APP_DIR"
