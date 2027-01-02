# VoiceKey Android 开发者与真机运维手册（Runbook）

> 架构设计与模块边界请先阅读 [`docs/PLUGIN_AND_ANDROID_ARCH.md`](../../docs/PLUGIN_AND_ANDROID_ARCH.md)。本手册聚焦**一键编译、测试、小企鹅 (`fcitx5`) 补丁打包、真机部署、无打扰诊断与排坑**。

---

## 1. 环境准备

| 工具 | 推荐版本 / 路径 | 用途 |
|---|---|---|
| Go | `1.27.3` | 编译 `mobile/vkcore` 与运行纯 Go `-race` 测试 |
| Android SDK | `platforms/android-36`、`build-tools/36.0.0` | `aapt2`、`d8`、`zipalign`、`apksigner` |
| Android NDK | `ndk/r30`（`ANDROID_NDK_HOME`） | 交叉编译 `libopus.a`（NEON）与 16KB 对齐 `libvkcore.so` |
| CMake + Ninja | `cmake >= 3.22` | 首次静态编译 `xiph/opus v1.5.2`（缓存于 `/tmp/vk-android-opus-arm64`） |
| JDK / Gradle | JDK 17+ / Gradle `9.8.2` (AGP `9.4.1`) | 构建与单测 Android APK |
| `apktool` + `smali`/`baksmali` | `apktool 2.11+` | 仅在使用 `scripts/patch-fcitx5-voicekey.sh` 修补官方小企鹅包时需要 |

---

## 2. 编译与验证步骤

### 2.1 编译核心 `libvkcore.so`（ARM64 NEON Opus + 16KB 页对齐）

```bash
# 从仓库根目录执行；自动编译并缓存 libopus.a，产物落盘至 mobile/android/app/src/main/jniLibs/arm64-v8a/libvkcore.so
./scripts/build-android-core.sh
```

> 脚本末尾会自动通过 `llvm-objdump -p` 校验所有 `LOAD` 段对齐为 `2**14`（16KB）。如需临时回退 WASM 编码器做对比测试，可设 `VOICEKEY_NATIVE_OPUS=0`。

### 2.2 运行 Go 回归测试（含并发竞争检测）

```bash
# 1. 并发与核心插件测试（覆盖异步预缓冲、取消竞态、静音不触发 20s 冷却）
go test -race -v ./internal/dsp/... ./pkg/vkplugin/... ./pkg/vkprofile/... ./mobile/vkcore/...

# 2. 校验零桌面依赖 Android 交叉编译红线
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build \
  ./internal/dsp/... ./internal/settings/... ./internal/providers/... \
  ./internal/opus/... ./internal/pb/... ./internal/jev/... ./internal/vktypes/... \
  ./internal/wasmhost/... ./internal/pluginrt/... ./pkg/... ./mobile/vkcore/...
```

### 2.3 构建与校验 Android APK

```bash
cd mobile/android

# 若宿主机访问 Maven/Google 需走本地代理，追加 -Dhttp.proxyHost=127.0.0.1 -Dhttp.proxyPort=<port> -Dhttps.proxyHost=...
gradle :app:testDebugUnitTest :app:assembleDebug :app:assembleRelease

# 1. 校验 16KB 页对齐
"$ANDROID_SDK_ROOT/build-tools/36.0.0/zipalign" -c -P 16 -v 4 app/build/outputs/apk/debug/app-debug.apk | tail -n 5

# 2. 校验 Release 包安全门禁：VoiceKeyDiagService 必须 exported=false，且无任何无障碍/悬浮窗权限
"$ANDROID_SDK_ROOT/build-tools/36.0.0/aapt2" dump xmltree --file AndroidManifest.xml \
  app/build/outputs/apk/release/app-release-unsigned.apk \
  | grep -E 'VoiceKeyDiagService|exported|ACCESSIBILITY|SYSTEM_ALERT_WINDOW'
```

### 2.4 一键生成小企鹅 (`fcitx5`) 长按空格内嵌 ColorOS 覆层包

```bash
# 先下载官方 BryceWG/fcitx5-android-bibi-keyboard 0.1.3-2 arm64-v8a release APK，再执行：
./scripts/patch-fcitx5-voicekey.sh \
  ./org.fcitx.fcitx5.android-0.1.3-2-0-gdf8e0324-arm64-v8a-release.apk \
  ./fcitx5-voicekey-coloros-signed.apk \
  /path/to/your-release-or-debug.keystore
```

---

## 3. 真机部署与小企鹅偏好配置

### 3.1 安装 VoiceKey（首次或升级）

```bash
adb install -r -g mobile/android/app/build/outputs/apk/debug/app-debug.apk
adb shell "pm grant com.voicekey.android android.permission.RECORD_AUDIO \
  && dumpsys deviceidle whitelist +com.voicekey.android \
  && cmd appops set com.voicekey.android RUN_ANY_IN_BACKGROUND allow \
  && am set-standby-bucket com.voicekey.android active"
```

### 3.1.1 官方原版 `Xime v3.8.1+` 纯插件接入（零 Fork，推荐）

1. 直接安装官方原版 `Xime-3.8.1-arm64-v8a.apk`（无需改写或重签宿主）；
2. 启动 VoiceKey（或 `su -c 'am startservice -n com.voicekey.android/.plugin.LocalBridgeService'`），被动监听 `127.0.0.1:18766`（`0 WakeLock / 0 定时器 / 20s 闲时自动释放堆与保活连接`）；
3. 前往独立插件与运维仓库 [`fumayulaa/xime-voicekey`](https://github.com/fumayulaa/xime-voicekey) 下载或构建 `voicekey-asr` 与 `voicekey-panel` 两枚 `.xipk`，执行 `./scripts/deploy-android.sh -s <serial> --rom <coloros16|magicos10>` 完成免亮屏部署、Token 同步与 ROM 防冻结白名单配置（详见该仓库 `docs/ANDROID_ANTIFREEZE_RUNBOOK.md`）。

> **ColorOS 16 提示**：若普通 `adb shell pm install` 触发系统安装确认卡住，在已 Root 设备上改用 `adb shell "su -c 'pm install -r -g /data/local/tmp/xxx.apk'"`。

### 3.2 小企鹅零数据丢失换装与偏好双写（CE + DE 必坑！）

> **关键坑点**：`fcitx5-android` 启动时会同时读取 CE（`/data/data/...`）与 DE（`/data/user_de/0/...`）两份 `shared_prefs`；只改其中一份会被重启覆写。且首次从官方签名切换至自有签名重装后，必须同步修正外部存储属主（`chown -R <NEW_UID>:<NEW_UID>` 与 `restorecon -R`），避免出现旧孤儿 UID 导致词库/主题不可写。

```bash
# 推荐配置（不占工具栏位 + 长按空格按住说话松手结束）：
#   show_voice_input_button   = false
#   space_long_press_behavior = VoiceInput
#   voice_input_tap_to_stop   = false   # 若习惯“长按开始、再点空格停止”改为 true

adb shell "su -c '
for p in \
  /data/data/org.fcitx.fcitx5.android/shared_prefs/org.fcitx.fcitx5.android_preferences.xml \
  /data/user_de/0/org.fcitx.fcitx5.android/shared_prefs/org.fcitx.fcitx5.android_preferences.xml; do
  sed -i \"s|name=\\\"show_voice_input_button\\\" value=\\\"true\\\"|name=\\\"show_voice_input_button\\\" value=\\\"false\\\"|g\" \"\$p\"
  sed -i \"s|name=\\\"voice_input_tap_to_stop\\\" value=\\\"true\\\"|name=\\\"voice_input_tap_to_stop\\\" value=\\\"false\\\"|g\" \"\$p\"
  sed -i \"s|<string name=\\\"space_long_press_behavior\\\">.*</string>|<string name=\\\"space_long_press_behavior\\\">VoiceInput</string>|g\" \"\$p\"
done
am force-stop org.fcitx.fcitx5.android
'"

# 启用并设为默认输入法，同时放行录音权限与 Doze 白名单
adb shell "ime enable org.fcitx.fcitx5.android/.input.FcitxInputMethodService \
  && ime enable com.voicekey.android/.ime.VoiceKeyImeService \
  && ime set org.fcitx.fcitx5.android/.input.FcitxInputMethodService \
  && pm grant org.fcitx.fcitx5.android android.permission.RECORD_AUDIO \
  && dumpsys deviceidle whitelist +org.fcitx.fcitx5.android"
```

---

## 4. 真机诊断与日志排查

### 4.1 观察长按空格真实 AIDL 链路

```bash
adb logcat -c
adb logcat -s VoiceKeyAIDL:I AsrkbLink:D AndroidRuntime:E
```

正常一次按住说话—松手提交的标志日志：
1. `I VoiceKeyAIDL: onBind`
2. `I VoiceKeyAIDL: createSession ready sid=1 readyMs=2`（`<= 10 ms` 为正常异步预缓冲）
3. `I VoiceKeyAIDL: writePcm first frame sid=1 bytes=6400 ... injected=false`
4. `I VoiceKeyAIDL: onPartial sid=1 provider=qwen ...`
5. `I VoiceKeyAIDL: stopSession sid=1 pushedBytes=...`
6. `I VoiceKeyAIDL: onFinal sid=1 provider=doubao latencyMs=... text='...'`

### 4.2 零焦点纯后台云端多 Profile 基准测试（仅 Debug 包可用）

不唤醒屏幕、不打扰前台应用，直接在真机 ARM64 JNI + 真实网络上回归全部 Profile：

```bash
adb push ./test_16k.wav /data/local/tmp/vk_test_16k.wav
adb shell "am startservice -n com.voicekey.android/.core.VoiceKeyDiagService \
  --es wav /data/local/tmp/vk_test_16k.wav \
  --es profiles privacy_dual,fast_qwen,high_privacy_strong,polish_dual \
  --es out /sdcard/Android/data/com.voicekey.android/files/diag_result.json"
# 等待 ~10s 后拉取结果并清理临时文件
adb shell "cat /sdcard/Android/data/com.voicekey.android/files/diag_result.json && rm -f /data/local/tmp/vk_test_16k.wav /sdcard/Android/data/com.voicekey.android/files/diag_result.json"
```

---

## 5. 快速回滚

- **切换回独立 VoiceKey 语音面板或其它已装输入法**：
  ```bash
  adb shell ime set com.voicekey.android/.ime.VoiceKeyImeService
  # 或切回系统定制输入法：
  adb shell ime set com.sohu.inputmethod.sogouoem/.SogouIME
  ```
- **仅停用 VoiceKey 并让小企鹅长按空格自动回退至言犀 BiBi**：直接卸载或禁用 `com.voicekey.android`，`AsrkbSpeechClient` 会自动顺延绑定 `com.brycewg.asrkb(.pro)`，无需重装小企鹅。
