#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
OUT_DIR="${OUT_DIR:-$ROOT_DIR/mobile/android/app/src/main/jniLibs/arm64-v8a}"
API_LEVEL="${ANDROID_API_LEVEL:-28}"
NDK_DIR="${ANDROID_NDK_HOME:-${ANDROID_SDK_ROOT:-/home/ccds/android-sdk}/ndk/r30}"
NATIVE_OPUS="${VOICEKEY_NATIVE_OPUS:-1}"
OPUS_CACHE_DIR="${OPUS_CACHE_DIR:-/tmp/vk-android-opus-arm64}"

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

BUILD_TAGS=""
EXTRA_CFLAGS=""
EXTRA_LDFLAGS="-Wl,-z,max-page-size=16384 -Wl,-z,common-page-size=16384 -llog"

if [[ "$NATIVE_OPUS" == "1" ]]; then
  OPUS_LIB="$OPUS_CACHE_DIR/install/lib/libopus.a"
  OPUS_INC="$OPUS_CACHE_DIR/install/include/opus"
  if [[ ! -f "$OPUS_LIB" ]]; then
    echo "[build-android-core] Building static ARM64 NEON libopus (100x faster than WASM interpreter on Android)..."
    mkdir -p "$OPUS_CACHE_DIR"
    if [[ ! -d "$OPUS_CACHE_DIR/src/.git" ]]; then
      git clone --depth 1 --branch v1.5.2 https://github.com/xiph/opus.git "$OPUS_CACHE_DIR/src"
    fi
    cmake -S "$OPUS_CACHE_DIR/src" -B "$OPUS_CACHE_DIR/build" \
      -DCMAKE_TOOLCHAIN_FILE="$NDK_DIR/build/cmake/android.toolchain.cmake" \
      -DANDROID_ABI=arm64-v8a \
      -DANDROID_PLATFORM="android-${API_LEVEL}" \
      -DCMAKE_BUILD_TYPE=Release \
      -DBUILD_SHARED_LIBS=OFF \
      -DOPUS_BUILD_TESTING=OFF \
      -DOPUS_BUILD_PROGRAMS=OFF \
      -DOPUS_BUILD_SHARED_LIBRARY=OFF \
      -DCMAKE_INSTALL_PREFIX="$OPUS_CACHE_DIR/install"
    cmake --build "$OPUS_CACHE_DIR/build" -j"$(nproc)"
    cmake --install "$OPUS_CACHE_DIR/build"
  fi
  BUILD_TAGS="-tags nativeopus"
  EXTRA_CFLAGS="-I${OPUS_INC}"
  EXTRA_LDFLAGS="${OPUS_LIB} -lm ${EXTRA_LDFLAGS}"
  echo "[build-android-core] Linking native ARM64 NEON libopus: $OPUS_LIB"
fi

mkdir -p "$OUT_DIR"
OUT_SO="$OUT_DIR/libvkcore.so"

echo "[build-android-core] Building arm64-v8a libvkcore.so (API $API_LEVEL, 16KB page aligned)..."
cd "$ROOT_DIR"
CGO_ENABLED=1 \
GOOS=android \
GOARCH=arm64 \
CC="$CC_BIN" \
CGO_CFLAGS="$EXTRA_CFLAGS" \
CGO_LDFLAGS="$EXTRA_LDFLAGS" \
go build $BUILD_TAGS -buildmode=c-shared -trimpath -ldflags="-s -w" -o "$OUT_SO" ./mobile/vkcore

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
