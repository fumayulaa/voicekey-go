#!/usr/bin/env bash
# Reproducibly patch an official fcitx5-android-bibi-keyboard arm64-v8a APK so:
#  1. Long-pressing Spacebar prioritizes com.voicekey.android/.plugin.ExternalSpeechPluginService
#     (with automatic fallback to BiBi Pro/OSS), eliminating any separate toolbar mic slot.
#  2. The inline voice overlay (jaygoo.widget.wlv.WaveLineView) is replaced with a crisp
#     hardware-accelerated ColorOS system-IME-aligned Canvas UI (title, dynamic hint,
#     39-bar Gaussian blue equalizer, bottom curved dome + vector microphone icon) and
#     appears immediately at 0ms without blank flash.
# Keeps resources.arsc, res/*, and all native lib/arm64-v8a/*.so untouched byte-for-byte.
set -euo pipefail

IN_APK="${1:?usage: $0 <fcitx5-bibi-arm64.apk> <out-signed.apk> [keystore]}"
OUT_APK="${2:?usage: $0 <fcitx5-bibi-arm64.apk> <out-signed.apk> [keystore]}"
KEYSTORE="${3:-/home/ccds/.android/debug.keystore}"
KEY_ALIAS="${KEY_ALIAS:-androiddebugkey}"
KS_PASS="${KS_PASS:-pass:android}"
KEY_PASS="${KEY_PASS:-pass:android}"
SDK_ROOT="${ANDROID_SDK_ROOT:-/home/ccds/android-sdk}"
BUILD_TOOLS="${ANDROID_BUILD_TOOLS:-$SDK_ROOT/build-tools/36.0.0}"
ANDROID_JAR="${ANDROID_JAR:-$SDK_ROOT/platforms/android-36/android.jar}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WLV_JAVA="$SCRIPT_DIR/../mobile/android/fcitx5-integration/WaveLineView.java"

WORKDIR="$(mktemp -d)"
trap 'rm -rf "$WORKDIR"' EXIT

# 1. Decode DEX only (-r keeps resources untouched)
apktool d -r -f -o "$WORKDIR/decoded" "$IN_APK"

# 2. Patch AsrkbSpeechClient candidate order + instant VoiceOverlay visibility
python3 - "$WORKDIR/decoded" <<'PY'
import pathlib, sys

root = pathlib.Path(sys.argv[1])

smali = root / "smali/org/fcitx/fcitx5/android/link/AsrkbSpeechClient.smali"
stxt = smali.read_text(encoding="utf-8")
old = """    new-instance v5, Landroid/content/ComponentName;

    .line 186
    .line 187
    const-string v7, "com.brycewg.asrkb.pro"

    .line 188
    .line 189
    invoke-direct {v5, v7, v0}, Landroid/content/ComponentName;-><init>(Ljava/lang/String;Ljava/lang/String;)V

    .line 190
    .line 191
    .line 192
    new-instance v7, Landroid/content/ComponentName;

    .line 193
    .line 194
    const-string v8, "com.brycewg.asrkb"

    .line 195
    .line 196
    invoke-direct {v7, v8, v0}, Landroid/content/ComponentName;-><init>(Ljava/lang/String;Ljava/lang/String;)V

    .line 197
    .line 198
    .line 199
    new-array v0, v6, [Landroid/content/ComponentName;

    .line 200
    .line 201
    aput-object v5, v0, v3

    .line 202
    .line 203
    aput-object v7, v0, v2"""

new = """    new-instance v9, Landroid/content/ComponentName;

    const-string v5, "com.voicekey.android"

    const-string v7, "com.voicekey.android.plugin.ExternalSpeechPluginService"

    invoke-direct {v9, v5, v7}, Landroid/content/ComponentName;-><init>(Ljava/lang/String;Ljava/lang/String;)V

    new-instance v5, Landroid/content/ComponentName;

    .line 186
    .line 187
    const-string v7, "com.brycewg.asrkb.pro"

    .line 188
    .line 189
    invoke-direct {v5, v7, v0}, Landroid/content/ComponentName;-><init>(Ljava/lang/String;Ljava/lang/String;)V

    .line 190
    .line 191
    .line 192
    new-instance v7, Landroid/content/ComponentName;

    .line 193
    .line 194
    const-string v8, "com.brycewg.asrkb"

    .line 195
    .line 196
    invoke-direct {v7, v8, v0}, Landroid/content/ComponentName;-><init>(Ljava/lang/String;Ljava/lang/String;)V

    .line 197
    .line 198
    .line 199
    const/4 v8, 0x3

    new-array v0, v8, [Landroid/content/ComponentName;

    .line 200
    .line 201
    aput-object v9, v0, v3

    .line 202
    .line 203
    aput-object v5, v0, v2

    const/4 v8, 0x2

    aput-object v7, v0, v8"""

if "com.voicekey.android" not in stxt:
    assert old in stxt, "AsrkbSpeechClient.smali candidate block not found"
    smali.write_text(stxt.replace(old, new, 1), encoding="utf-8")

# Make WaveformView VISIBLE immediately on showVoiceOverlay() (no 200ms blank flash)
lam = root / "smali/org/fcitx/fcitx5/android/input/keyboard/CommonKeyActionListener$$ExternalSyntheticLambda3.smali"
ltxt = lam.read_text(encoding="utf-8")
old_vis = """    invoke-virtual {v7, v0}, Lorg/fcitx/fcitx5/android/input/voice/WaveformView;->setWaveformColor(I)V

    .line 283
    .line 284
    .line 285
    const/4 v0, 0x4

    .line 286
    invoke-virtual {v7, v0}, Landroid/view/View;->setVisibility(I)V"""
new_vis = old_vis.replace("const/4 v0, 0x4", "const/4 v0, 0x0", 1)
if old_vis in ltxt:
    lam.write_text(ltxt.replace(old_vis, new_vis, 1), encoding="utf-8")

# Strip R8-inlined SurfaceView.getHolder() teardown in WaveformView.onDetachedFromWindow()
# because our ColorOS WaveLineView is a pure hardware-accelerated android.view.View.
wvf = root / "smali/org/fcitx/fcitx5/android/input/voice/WaveformView.smali"
wtxt = wvf.read_text(encoding="utf-8")
import re
wtxt_new, n = re.subn(
    r"    :try_start_3\n.*?    :try_end_3\n    \.catchall \{:try_start_3 \.\. :try_end_3\} :catchall_1\n",
    "",
    wtxt,
    count=1,
    flags=re.S,
)
assert n == 1, "SurfaceView.getHolder() block not found in WaveformView.smali"
wvf.write_text(wtxt_new, encoding="utf-8")
PY

# 3. Compile ColorOS-aligned WaveLineView.java -> DEX -> smali and replace jaygoo.widget.wlv
mkdir -p "$WORKDIR/wlv/classes" "$WORKDIR/wlv/dex" "$WORKDIR/wlv/smali"
javac --release 17 -cp "$ANDROID_JAR" -d "$WORKDIR/wlv/classes" "$WLV_JAVA"
"$BUILD_TOOLS/d8" --min-api 23 --lib "$ANDROID_JAR" --output "$WORKDIR/wlv/dex" "$WORKDIR/wlv/classes/jaygoo/widget/wlv/WaveLineView.class"
baksmali d "$WORKDIR/wlv/dex/classes.dex" -o "$WORKDIR/wlv/smali"
rm -f "$WORKDIR/decoded/smali/jaygoo/widget/wlv/"*.smali
cp "$WORKDIR/wlv/smali/jaygoo/widget/wlv/WaveLineView.smali" "$WORKDIR/decoded/smali/jaygoo/widget/wlv/WaveLineView.smali"

# 4. Assemble updated classes.dex
smali a "$WORKDIR/decoded/smali" -o "$WORKDIR/classes.dex"

# 5. Patch binary AXML AndroidManifest.xml (<queries> += com.voicekey.android) & repack APK
python3 - "$IN_APK" "$WORKDIR/classes.dex" "$WORKDIR/unsigned.apk" <<'PY'
import struct, sys, zipfile

src_apk, new_dex_path, out_apk = sys.argv[1], sys.argv[2], sys.argv[3]

def patch_axml_add_query_package(raw: bytes, pkg: str) -> bytes:
    f_type, f_hdr, f_sz = struct.unpack_from("<HHI", raw, 0)
    assert f_type == 0x0003 and f_hdr == 8 and f_sz == len(raw)
    sp_off = 8
    sp_type, sp_hdr, sp_sz, str_cnt, style_cnt, flags, str_start, style_start = struct.unpack_from("<HHIIIIII", raw, sp_off)
    assert sp_type == 0x0001 and style_cnt == 0 and (flags & 0x100) == 0
    offsets = list(struct.unpack_from(f"<{str_cnt}I", raw, sp_off + sp_hdr))
    str_data_base = sp_off + str_start
    strings = []
    for off in offsets:
        p = str_data_base + off
        slen, = struct.unpack_from("<H", raw, p)
        strings.append(raw[p + 2 : p + 2 + slen * 2].decode("utf-16le"))
    if pkg in strings:
        return raw
    pkg_idx = strings.index("package")
    old_val_idx = strings.index("com.brycewg.asrkb")
    new_val_idx = len(strings)
    strings.append(pkg)
    new_offsets, buf = [], bytearray()
    for s in strings:
        new_offsets.append(len(buf))
        buf += struct.pack("<H", len(s)) + s.encode("utf-16le") + b"\x00\x00"
    while len(buf) % 4 != 0:
        buf += b"\x00"
    new_str_cnt = len(strings)
    new_str_start = sp_hdr + new_str_cnt * 4
    new_sp_sz = new_str_start + len(buf)
    new_sp = struct.pack("<HHIIIIII", sp_type, sp_hdr, new_sp_sz, new_str_cnt, 0, flags, new_str_start, 0)
    new_sp += struct.pack(f"<{new_str_cnt}I", *new_offsets) + bytes(buf)
    rest = bytearray()
    pos = sp_off + sp_sz
    inserted = False
    while pos < len(raw):
        c_type, c_hdr, c_sz = struct.unpack_from("<HHI", raw, pos)
        chunk = raw[pos : pos + c_sz]
        rest += chunk
        pos += c_sz
        if not inserted and c_type == 0x0102:
            el_name = struct.unpack_from("<I", chunk, 20)[0]
            attr_start, _, attr_cnt = struct.unpack_from("<HHH", chunk, 24)
            if el_name == pkg_idx and attr_cnt == 1:
                a_off = 16 + attr_start
                raw_val = struct.unpack_from("<I", chunk, a_off + 8)[0]
                tv_data = struct.unpack_from("<I", chunk, a_off + 16)[0]
                if raw_val == old_val_idx and tv_data == old_val_idx:
                    e_type, _, e_sz = struct.unpack_from("<HHI", raw, pos)
                    assert e_type == 0x0103
                    end_chunk = raw[pos : pos + e_sz]
                    rest += end_chunk
                    pos += e_sz
                    dup_start = bytearray(chunk)
                    struct.pack_into("<I", dup_start, a_off + 8, new_val_idx)
                    struct.pack_into("<I", dup_start, a_off + 16, new_val_idx)
                    rest += dup_start + end_chunk
                    inserted = True
    assert inserted
    return struct.pack("<HHI", f_type, f_hdr, 8 + len(new_sp) + len(rest)) + new_sp + bytes(rest)

new_dex = open(new_dex_path, "rb").read()
with zipfile.ZipFile(src_apk, "r") as zin, zipfile.ZipFile(out_apk, "w") as zout:
    new_manifest = patch_axml_add_query_package(zin.read("AndroidManifest.xml"), "com.voicekey.android")
    for info in zin.infolist():
        if info.filename.startswith("META-INF/") and (
            info.filename.endswith((".SF", ".RSA", ".DSA", ".EC"))
            or info.filename == "META-INF/MANIFEST.MF"
        ):
            continue
        data = new_manifest if info.filename == "AndroidManifest.xml" else (
            new_dex if info.filename == "classes.dex" else zin.read(info.filename)
        )
        zi = zipfile.ZipInfo(info.filename)
        zi.compress_type = info.compress_type
        zi.date_time = info.date_time
        zi.external_attr = info.external_attr
        zout.writestr(zi, data)
PY

"$BUILD_TOOLS/zipalign" -P 16 -f 4 "$WORKDIR/unsigned.apk" "$WORKDIR/aligned.apk"
"$BUILD_TOOLS/apksigner" sign \
  --ks "$KEYSTORE" \
  --ks-key-alias "$KEY_ALIAS" \
  --ks-pass "$KS_PASS" \
  --key-pass "$KEY_PASS" \
  --out "$OUT_APK" \
  "$WORKDIR/aligned.apk"
"$BUILD_TOOLS/apksigner" verify -v "$OUT_APK"
"$BUILD_TOOLS/zipalign" -c -P 16 -v 4 "$OUT_APK" | tail -n 5
echo "Patched ColorOS-aligned fcitx5 APK ready: $OUT_APK"
