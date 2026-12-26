#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

DEFAULT_VERSION="$(sed -n 's/^const AppVersion = "\([^"]*\)"/\1/p' "$ROOT/cmd/voicekey/main.go" | head -n1)"
VERSION="${VERSION:-${DEFAULT_VERSION:-1.0.7}}"
BUNDLE_ID="${BUNDLE_ID:-local.ccds.voicekey}"
OUT_DIR="${OUT_DIR:-$ROOT/dist}"
APP_DIR="$OUT_DIR/VoiceKey.app"
DMG_PATH="$OUT_DIR/VoiceKey_${VERSION}_macos.dmg"

mkdir -p "$OUT_DIR"
rm -rf "$APP_DIR"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"

echo "==> Building macOS arm64 binaries (CGO_ENABLED=0)..."
export CGO_ENABLED=0
GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o "$APP_DIR/Contents/MacOS/VoiceKey" ./cmd/voicekey
GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o "$APP_DIR/Contents/MacOS/vkctl" ./cmd/vkctl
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
  <key>NSAppleEventsUsageDescription</key>
  <string>VoiceKey 需要辅助功能与事件控制在当前光标位置输入识别文本。</string>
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
  if ! codesign --force -s "$CERT" "$APP_DIR/Contents/MacOS/vkctl"; then
    if [[ "${REQUIRE_SIGNED:-0}" == "1" ]]; then
      echo "ERROR: codesign failed for vkctl with REQUIRE_SIGNED=1" >&2
      exit 1
    fi
    codesign --force -s - "$APP_DIR/Contents/MacOS/vkctl"
  fi
  if [[ "$CERT" != "-" ]]; then
    if ! codesign --force --deep -s "$CERT" "$APP_DIR"; then
      if [[ "${REQUIRE_SIGNED:-0}" == "1" ]]; then
        echo "ERROR: codesign failed for VoiceKey.app with REQUIRE_SIGNED=1 (unlock login.keychain-db in local Terminal)" >&2
        exit 1
      fi
      echo "WARN: persistent signing with $CERT failed (see error above); falling back to ad-hoc signature. Run './scripts/package-macos.sh' in local macOS Terminal once to apply persistent ccds-local-sign." >&2
      codesign --force --deep -s - "$APP_DIR"
    fi
  else
    if [[ "${REQUIRE_SIGNED:-0}" == "1" ]]; then
      echo "ERROR: signing identity $CERT not found with REQUIRE_SIGNED=1" >&2
      exit 1
    fi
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
