# VoiceKey-Go — 纯 Go (`CGO_ENABLED=0`) 跨平台低延迟语音输入与 WASM 插件宿主

基于 **`Go 1.27.3`** + **`egoist/mygo` 1.0 (`v1.0.0-beta.16`)** + **`tetratelabs/wazero` (`v1.12.0`)** 构建的全平台零 CGO 原生桌面语音输入产品。在不依赖任何 WebView 主界面、Node/Bun/Python 运行时或外部 C 动态库的前提下，单二进制完整承载 **9 路内置云端 ASR 引擎**、**`Jev` 多通道智能择优**、**`group/<id>` 故障转移路由组**、**四端零 CGO 原生热键与流式注入** 以及 **仿 `yetone/magpie` 的安全沙盒 WASM 语音插件生态**。


## Native UI & Real-Time Streaming Display (`egoist/mygo` Pure-Go `@2x`)

VoiceKey renders crisp, zero-focus-stealing native desktop overlays (`DisableFocus: true`, active monitor `WorkArea` / caret-aware placement) and reactive Settings pages via `egoist/mygo/ui`:

| Live Streaming HUD Pill (`▍` Tail-Window + Waveform) | Focus/Caret Safety Hold (2-Line Pending Confirm) |
| :---: | :---: |
| ![HUD Live Streaming](docs/screenshots/01-hud-streaming-live.png) | ![HUD Pending Confirm](docs/screenshots/02-hud-pending-confirm.png) |

| Multi-Channel Concurrent Streaming Picker (`channel: "all"`) | Live 6-Engine Latency & Dynamic Correction Compare |
| :---: | :---: |
| ![Multi-Channel Pick](docs/screenshots/03-pick-multichannel-stream.png) | ![Multi-Channel Compare](docs/screenshots/04-settings-stream-compare.png) |

| Recognition Engines, Multi-Channel Selector & Stream-Diff | WASM ABI v1 Sandbox Plugins & Smart Failover Routing |
| :---: | :---: |
| ![Recognition & Stream-Diff](docs/screenshots/05-settings-recognize-streaming.png) | ![WASM Plugins & Routing](docs/screenshots/06-settings-plugins-routing.png) |

## Headless Real-Machine Diagnostics & IPC Automation CLI (`voicekey diag` / `vkctl`)

Verify real hardware audio capture (WASAPI / CoreAudio / PulseAudio), low-level hotkey hook installation & `<50µs` async dispatch, per-slot isolated Opus 80B CBR + `wazero` WASM sandboxing, and multi-channel cloud streaming E2E **headlessly without GUI popups or stealing desktop focus**:

```bash
# Full headless hardware + live multi-channel ASR E2E diagnostic report (JSON)
voicekey diag --json --test-mic-ms 450 --test-hook-ms 200 --live-asr sample_16k.wav --providers doubao,qwen

# Inspect running desktop daemon status, enumerate microphones, and switch mic / channels live via IPC
vkctl status
vkctl mics
vkctl set-mic "Microphone Array"
vkctl set-channel all --multi doubao,qwen,iflytek
vkctl test-wav sample_16k.wav --channel all
vkctl sim-tap
vkctl pick 1
vkctl quit
```

## 核心特性

1. **100% `CGO_ENABLED=0` 单二进制跨六端直出**
   - 单机交叉编译直出 `darwin/{arm64,amd64}`、`windows/{amd64,arm64}`、`linux/{amd64,arm64}` 及 `.deb` / `.dmg` 安装包。
   - 内嵌基于 `wasi-sdk` 定点编译的 `236.4 KiB` 位精确 `libopus.wasm`，完整支持 SILK `VOIP`（豆包 16kbps）、`AUDIO`（微信输入法 64kbps、搜狗 16kbps）与严格 **80B 32kbps CBR + `OPUS_GET_FINAL_RANGE`**（百度）。
2. **GPU 原生无焦穿透 HUD 与多路候选面板（`egoist/mygo` 1.0）**
   - **680×120 悬浮波形胶囊 (`Hud`)**：`Panel: true` + `DisableFocus: true` + `IgnoreMouseEvents: true`，60fps 三层渐变正弦波实时电平与流式草稿预览，空闲 0% CPU。
   - **520px 多通道候选面板 (`Pick`)**：按候选行数动态计算窗口尺寸，支持 `1–9` / `↑↓` / `Enter` / `Esc` 秒选上屏并自动将焦点归还目标编辑器。
   - **860×600 全功能设置与首次引导 (`Settings`)**：覆盖权限向导、识别引擎、插件市场与容灾路由、账号 WebView 登录（原生读取 `HttpOnly` Cookie）、通道延迟对比赛马、Jev 择优、快捷键录制、20 段麦克风实时电平表与录音期系统音量平滑压低。
3. **全 9 路内置云端 ASR + `Jev` 择优 + 离线子进程无缝兼容**
   - 内置 `doubao`、`wetype`（`secp128r1` ECDH + AES-256-ECB + Snappy）、`qwen`、`baidu`、`sogou`、`iflytek`（`wpgs` 动态修正）、`chatterfly`（RSA-OAEP-3072 + AES-256-CBC）、`qwenapp`、`bageshuo` 以及 `jev` 智能择优器。
   - 100% 兼容原版 VoiceKey 数据目录下的 `settings.json` 与 `0600` `accounts.json`，并通过 `--offline-worker` JSON-lines 协议无缝桥接离线大模型子进程。
4. **VoiceKey WASM ABI v1 安全沙盒插件与 `voicekey plugin` 全生命周期 CLI**
   - 一份 `.wasm`（`GOOS=wasip1 GOARCH=wasm -buildmode=c-shared`）跨 macOS / Windows / Linux 全架构通吃，`wazero` AOT 编译缓存冷启毫秒级、单帧预算 `<0.5 ms`。
   - **零死锁单 Actor 并发模型 + 零文件挂载 + `manifest.net.allowed_hosts` 域名白名单与私网/云元数据 SSRF 拦截**。
   - 支持 `voicekey://plugin/add?repo=...&ref=...&sha256=...` Deep Link 强制权限确认弹窗，以及 `group/<id>`（`order` / `rotate` / `smart` / `weight` + 指数退避冷却）容灾路由组。
5. **插件套插件（Plugin-in-Plugin）多配置引擎与 Android 零无障碍生态**
   - 核心识别与音频 DSP（`internal/dsp`、`pkg/vkplugin`、`pkg/vkprofile`）100% 脱离桌面 UI 依赖，支持声明式 `profiles.json` 任意递归嵌套 `pipeline` / `parallel` / `failover` / `profile_ref`（含循环引用检测、512 帧异步预缓冲与干净静音不触发 20s 冷却保护）。
   - **Android 16 16KB 页对齐 + ARM64 NEON 原生 `libopus`（`-tags nativeopus`）**：通过 `mobile/vkcore` C/JNI 共享库（`libvkcore.so`）赋能 `mobile/android`，坚守 **0 无障碍（AccessibilityService）、0 悬浮窗权限** 安全红线。
   - **官方原版 `Xime v3.8.1+` 纯插件零 Fork 接入**：新增 `pkg/vkbridge` + `LocalBridgeService` 本机回环 WS/HTTP 桥接（仅 `127.0.0.1:18766`、强制 256-bit 随机 Token 鉴权、裸 `16kHz PCM` 无二次 gzip、**0 `WAKE_LOCK` / 0 闲时定时器 / 20s 闲时自动归还堆与关闭外网保活连接**）；配套 `voicekey-asr` / `voicekey-panel` `.xipk` 插件、防冻结脚本与真机探针由独立单源仓库 [`fumayulaa/xime-voicekey`](https://github.com/fumayulaa/xime-voicekey) 维护。
   - **小企鹅 (`fcitx5`) 长按空格原生内嵌**：通过 AIDL `ExternalSpeechPluginService` 直连小企鹅长按空格通道（不占工具栏麦克风位），配套 ColorOS 系统定制输入法同款 39 柱高斯蓝声波覆层（`WaveLineView.java`）与按住说话/松手即上屏手势；同时保留独立多配置 `VoiceKeyImeService` 兜底面板。
   - 架构拆解、构建部署、真机基准与后续接手路线图详见 [`docs/PLUGIN_AND_ANDROID_ARCH.md`](docs/PLUGIN_AND_ANDROID_ARCH.md) 与 [`mobile/android/README.md`](mobile/android/README.md)。

## 快速上手

### 1. 环境自检与直接运行

```bash
# 运行内置 Opus CBR、平台权限与引擎注册自检
./voicekey doctor --json

# 启动桌面驻留应用（托盘 + 全局单修饰键长按说话 / 点按开关）
./voicekey

# Linux Wayland (Sway / Hyprland / KDE / GNOME) 合成器快捷键绑定 (<10ms IPC)
./vkctl toggle
./vkctl status
```

### 2. 安装包构建

```bash
# 一键交叉编译全 6 端二进制压缩包 + 示例 WASM 插件 + SHA256SUMS
./scripts/build-all.sh

# 构建 Linux amd64 / arm64 .deb 安装包（自动注册桌面图标与 voicekey:// 协议）
./scripts/package-linux.sh

# 在 macOS 构建 Universal VoiceKey.app（自动检测 ccds-local-sign 持久签名保活 TCC 权限）与 DMG
./scripts/package-macos.sh
```

### 3. WASM 语音插件全生命周期 CLI

```bash
# 初始化 Go 或 Rust WASM 插件工程模板
./voicekey plugin init my-asr --lang go

# 校验导出符号、计算 SHA-256 并打包插件
./voicekey plugin pack ./examples/plugins/mock-ws-asr --out ./dist/plugin-pkg

# 从 GitHub 仓库、URL 或本地目录安装插件（强制校验 SHA-256 与网络白名单）
./voicekey plugin add ./examples/plugins/mock-ws-asr --yes
./voicekey plugin list

# 在沙盒内使用 16kHz WAV 实测 WASM 插件或内置引擎的编译耗时、首字延迟与转写结果
./voicekey plugin test mock-ws-asr ./sample.wav --json
./voicekey test-builtin --fast doubao ./sample.wav

# 开发期监听源码变更并经 ipc.sock 免重启原子热替换运行中插件
./voicekey plugin dev ./examples/plugins/mock-ws-asr
```

### 4. 多配置 Profile CLI 与 Android / 小企鹅构建

```bash
# 查看、初始化、校验与实测多配置语音方案（privacy_dual / fast_qwen / high_privacy_strong / polish_dual）
./voicekey profile list
./voicekey profile init --file ./profiles.json
./voicekey profile validate --file ./profiles.json
./voicekey profile test --profile privacy_dual --wav ./sample_16k.wav --json

# 编译 Android arm64-v8a 16KB 页对齐核心库（自动静态编译 ARM64 NEON libopus v1.5.2）
./scripts/build-android-core.sh

# 编译与单测 Android APK（完整指南与小企鹅长按空格补丁详见 mobile/android/README.md）
cd mobile/android && gradle :app:testDebugUnitTest :app:assembleDebug :app:assembleRelease
./scripts/patch-fcitx5-voicekey.sh <fcitx5-bibi-arm64.apk> <fcitx5-voicekey-signed.apk>
```

## 仓库目录结构

- `cmd/voicekey`：桌面原生主程序、`voicekey plugin` / `voicekey profile` CLI、`doctor` 自检与内置 WAV 测试器
- `cmd/vkctl`：轻量 JSON-RPC 2.0 本地控制客户端（适配 Linux Wayland 全局快捷键与脚本联动）
- `internal/dsp`：纯 Go 流式音频 DSP（McAdams + WSOLA 声纹脱敏、RMS 电平），零桌面依赖
- `internal/opus`：桌面端 `wazero` + `libopus.wasm` 零 CGO 四模式位精确编码器；Android 端 `-tags nativeopus` 静态链接 ARM64 NEON `libopus`
- `pkg/vkplugin` & `pkg/vkprofile`：可递归嵌套的插件套插件编排引擎（`Pipeline`/`Parallel`/`Failover`/`OpenAIHTTP`）与声明式多配置 `profiles.json` 运行时
- `mobile/vkcore`：跨端 C ABI + Android JNI 桥接层，产出 16KB 页对齐 `libvkcore.so`
- `mobile/android`：Android 双形态宿主（`ExternalSpeechPluginService` / `FxliangVoiceInputProviderService` / `VoiceKeyRecognitionService` + 独立 `VoiceKeyImeService` + `fcitx5-integration/` ColorOS 覆层源码），详见 [`mobile/android/README.md`](mobile/android/README.md)
- `docs/PLUGIN_AND_ANDROID_ARCH.md`：分层架构边界、AIDL 协议、真机基准数据与后续接手优化路线图
- `internal/wasmhost`：VoiceKey WASM ABI v1 宿主运行时（`voicekey_host` 导入、SSRF 防护、64MiB 内存上限与 KV 隔离存储）
- `pkg/wasmguest` & `examples/plugins/mock-ws-asr`：Go `wasip1` Reactor 插件 SDK 与可运行流式 WebSocket ASR 示例插件
- `internal/pluginrt` & `internal/pluginmgr`：统一引擎注册表、`group/<id>` 故障转移路由组、`plugins.lock` 原子仓库、`.prev/` 单代回滚与 `voicekey-plugin` 社区市场检索
- `internal/providers` / `internal/jev` / `internal/offline` / `internal/settings`：全 9 路云端 ASR、`Jev` 择优、离线 Worker 桥接与原版 100% 兼容配置存储
- `internal/platform` / `internal/audio` / `internal/controller` / `internal/ui`：macOS (`purego`) / Windows (`x/sys/windows`) / Linux (X11 XI2 + Wayland Portal) 零 CGO 原生钩子、20ms 平滑压音量、`mygo` 音频采集状态机与全套 GPU 原生桌面界面
