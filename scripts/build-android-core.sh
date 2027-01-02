#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
OUT_DIR="${OUT_DIR:-$ROOT_DIR/mobile/android/app/src/main/jniLibs/arm64-v8a}"
API_LEVEL="${ANDROID_API_LEVEL:-28}"
NDK_DIR="${ANDROID_NDK_HOME:-${ANDROID_SDK_ROOT:-/home/ccds/android-sdk}/ndk/r30}"

if [[ ! -d "$NDK_DIR" ]]; then
  echo "ERROR: Android NDK not found at $NDK_DIR (set ANDROID_NDK_HOME)" >&2
  exit 1
fi

TOOLCHAIN="$NDK_DIR/toolchains/llvm/prebuilt/linux-x86_64/bin"
CC_BIN="$TOOLCHAIN/aarch64-linux-android${API_LEVEL}-clang"
OBJDUMP_BIN="$TOOLCHAIN/llvm-objdump"

if [[ ! -x "$CC_BIN" ]]; then
  echo "ERROR: NDK clang not found at $CC_BIN" >&2
  exit 1
fi

mkdir -p "$OUT_DIR"
OUT_SO="$OUT_DIR/libvkcore.so"

echo "[build-android-core] Building arm64-v8a libvkcore.so (API $API_LEVEL, 16KB page aligned)..."
cd "$ROOT_DIR"
CGO_ENABLED=1 \
GOOS=android \
GOARCH=arm64 \
CC="$CC_BIN" \
CGO_LDFLAGS="-Wl,-z,max-page-size=16384 -Wl,-z,common-page-size=16384 -llog" \
go build -buildmode=c-shared -trimpath -ldflags="-s -w" -o "$OUT_SO" ./mobile/vkcore

ls -lh "$OUT_SO"

if [[ -x "$OBJDUMP_BIN" ]]; then
  echo "[build-android-core] Verifying ELF 16KB (2**14) LOAD alignment..."
  "$OBJDUMP_BIN" -p "$OUT_SO" | grep -E "LOAD" | head -n 6
  if "$OBJDUMP_BIN" -p "$OUT_SO" | grep "LOAD" | grep -vqE "align 2\*\*(14|15|16)"; then
    echo "ERROR: LOAD segment alignment is smaller than 16KB (2**14)!" >&2
    exit 1
  fi
  echo "[build-android-core] 16KB page alignment check: PASS"
fi
