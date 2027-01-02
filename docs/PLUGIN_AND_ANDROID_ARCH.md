# VoiceKey-Go 插件套插件架构、Android 工程与交接维护指南

> 本文档面向后续接手开发、调试与多端推广的工程师 / Agent，覆盖分层边界、插件组合模型、小企鹅 (`fcitx5`) 长按空格原生内嵌方案、安全门禁、真机实测基准与下一阶段优化路线图。日常构建与真机操作命令见 [`mobile/android/README.md`](../mobile/android/README.md)。

---

## 1. 四层架构与依赖边界（零桌面泄漏）

| 层级 | 包 / 目录 | 平台依赖 | 可嵌入形态 |
|---|---|---|---|
| **L1 · 纯 Go 语音核心与 DSP** | `internal/dsp`、`internal/vktypes`、`internal/opus`、`internal/pb`、`internal/jev`、`internal/providers`（9 路云端流式 ASR）、`internal/settings`、`internal/wasmhost`、`internal/pluginrt` | **无**（CI 强制校验 `GOOS=android GOARCH=arm64 CGO_ENABLED=0` 全量通过） | 桌面 / 服务端 / Android / iOS |
| **L2 · 插件套插件编排引擎** | `pkg/vkplugin`（`PipelineProvider`、`ParallelProvider`、`FailoverProvider`、`OpenAIHTTPProvider`、`AudioPlugin` 链、`TextPlugin` 链） | **无**（统一实现并复用 `vktypes.Provider` 接口） | Go SDK / 任意嵌套子插件 |
| **L3 · 多配置声明式运行时** | `pkg/vkprofile`（`Bundle`、`Profile`、递归 `NodeSpec` + 环路检测、`Engine`、`Engine.AsProvider()`） | **无** | 桌面 CLI (`voicekey profile`) 与移动端共用同一份 `profiles.json` |
| **L4 · 平台薄壳层** | 桌面端（`internal/audio`、`internal/platform`、`internal/ui`、`cmd/voicekey`）；移动端（`mobile/vkcore` C/JNI `libvkcore.so`、`mobile/android` 双形态插件 + 极简语音 IME） | 仅最外层薄壳触碰 OS API | macOS / Windows / Linux / Android 16 (16KB 页对齐) |

### 关键架构约束（切勿破坏）
1. **L1–L3 严禁反向 import `internal/audio` / `internal/ui` / `internal/platform`**：`internal/audio` 绑定了桌面音频驱动与 `mygo`；任何流式 DSP 逻辑必须留在 `internal/dsp`（`internal/audio/anonymize.go` 仅保留兼容别名）。`.github/workflows/ci.yml` 的 `Verify Zero-Desktop-Dependency Android ARM64 Core Build` 步骤会在每次 push 强制守门。
2. **Android 端 Opus 必须静态链接原生 ARM64 NEON `libopus`（`-tags nativeopus`）**：`wazero` 在 `GOOS=android` 下无 JIT 编译器，会回退至纯 Go WASM 解释器（单帧编码 ~62 ms，双路耗时暴涨至 13.2 s）。`internal/opus/native_cgo.go` 配合 `scripts/build-android-core.sh` 编译静态 `libopus v1.5.2`，在保留桌面端 100% `CGO_ENABLED=0` 的前提下，将 Android 端双路总耗时压降 84% 至 `~1.9 s`、进程 PSS 降至 `~43 MB`。

---

## 2. 插件套插件（Plugin-in-Plugin）与多配置运行时

所有组合节点本身均实现标准 `vkplugin.Provider`（输入 16 kHz 单声道 PCM16，输出 `TranscriptEvent` 流），因此可以任意递归套娃：

- **音频前置插件链（`AudioPlugin`）**：`LeadSilenceAudioPlugin` → `GainAudioPlugin` → `VoicePrivacyAudioPlugin`（McAdams + WSOLA 声纹脱敏；遇到 `Kind == "offline"` 离线引擎时自动跳过）→ `ChainAudioPlugin`。
- **复合 ASR 拓扑节点（`NodeSpec`）**：
  - `provider`：9 路内置云端流式引擎（`doubao` / `qwen` / `wetype` / `baidu` / `sogou` / `iflytek` / `chatterfly` / `qwenapp` / `bageshuo`）、`openai:<name>` BYOK HTTP ASR 或外部 WASM 插件。
  - `parallel`：多通道并发扇出，每槽独立音频队列与 Opus 编码器，支持 `primary` / `fastest` / `longest` / `jev` 择优策略与 `CandidateObserver` 实时候选流。
    - **零阻塞异步建连 + 512 帧预缓冲**（`pkg/vkplugin/parallel.go`）：`StartSession()` 立即返回（实测 `2 ms`，消除原 793 ms Binder 首帧阻塞），后台并发建连并在建连完成前缓冲音频帧，彻底避免开口吞字。
    - **干净静音不误触 20s 冷却**：若至少一路识别通道健康返回空文本（如误触空格静音），结为 `EventFinal("")` 而非 `EventError`，避免外层 `FailoverProvider` 误将主力双路拉黑 20 秒。
  - `failover`：顺序/轮询容灾，内置 15 s 流中 PCM 重放缓冲（主力中途断流可无缝切备线补推音频）。
  - `pipeline`：给任意子节点包一层局部音频/文本中间件。
  - `profile_ref`：按 ID 引用另一套 Profile 作为子插件（解析与编译期均做环路检测）。
- **文本后置插件链（`TextPlugin`）**：`HotwordTextPlugin` → `PunctuationTextPlugin` → `OpenAIPolishTextPlugin`（严格超时 + 无损回退原文）→ `ChainTextPlugin`。

### 内置 4 套预设 Profile（`pkg/vkprofile/defaults.go`）
| Profile ID | 名称 | 内部插件拓扑 | 适用场景 |
|---|---|---|---|
| `privacy_dual` | 双路隐私主力（豆包+千问） | `McAdams 标准` → `failover(parallel(doubao, qwen) → wetype)` → 热词纠偏 | 日常默认主力，兼顾隐私、速度与准确率 |
| `fast_qwen` | 极速单路千问 | `McAdams 标准` → `qwen` | 低延迟短句 |
| `high_privacy_strong` | 强脱敏隐私模式 | `McAdams 强档` → `parallel(doubao, qwen)` | 对声纹保护要求更高的场景 |
| `polish_dual` | 双路识别 + AI 润色 | `profile_ref(privacy_dual)` → `OpenAIPolishTextPlugin`（超时无损回退） | 长段口述整理与标点润色 |

---

## 3. Android 双形态架构、小企鹅 (`fcitx5`) 与官方原版 `Xime v3.8.1` 纯插件接入

### 3.1 五大入口（统一复用进程内单例 `VoiceKeyRuntime` + `libvkcore.so`）
1. **`LocalBridgeService` + `pkg/vkbridge`（官方原版 Xime v3.8.1 零 Fork 主力通道）**：纯 Go `net.Listen("tcp", "127.0.0.1:18766")` 被动 `epoll_wait` 回环服务，强制 256-bit 随机 `X-VoiceKey-Token` 常量时间鉴权、直收裸 `16kHz/16bit/mono PCM` 二进制帧（禁用 permessage-deflate 零二次 gzip）、**0 `WAKE_LOCK` / 0 闲时定时器 / 0 闲时云端长连接**，会话归零 20s 后触发单次 `providers.CloseIdleConnections() + runtime.GC() + debug.FreeOSMemory()` 归还堆内存；配套 `.xipk` 插件、CI 发版与 ColorOS 16 / MagicOS 10 防冻结脚本独立维护于 [`fumayulaa/xime-voicekey`](https://github.com/fumayulaa/xime-voicekey)。
2. **`ExternalSpeechPluginService`**（小企鹅内嵌通道）：实现 `com.brycewg.asrkb.aidl.IExternalSpeechService` 线级兼容协议（`startPcmSession` / `writePcm` / `finishPcm` + 实时 RMS `onAmplitude` 回调）。供 `fcitx5` 长按空格原生直连；未传 `vendorId` 时自动跟随 VoiceKey 当前激活的 Profile。
3. **`FxliangVoiceInputProviderService`**：实现 `org.fcitx.fcitx5.android.common.ipc.IVoiceInputProvider`（`org.fcitx.fcitx5.android.plugin.VOICE_INPUT`），面向支持 `fxliang` IPC 插件规范的输入法。
4. **`VoiceKeyRecognitionService`**：标准 `android.speech.RecognitionService`，兼容系统级语音识别调用。
5. **`VoiceKeyImeService`**（独立兜底模式）：极简多配置语音输入法面板（共享 `VoiceKeyPanelView`，支持面板内双路候选胶囊原位替换、Profile 热切、说完自动切回键盘），不含任何自研拼音底座。

### 3.2 小企鹅 (`fcitx5`) 长按空格调用链路（零工具栏占位 · 零切 IME）

```mermaid
sequenceDiagram
    participant U as 用户（小企鹅中文拼音）
    participant F as fcitx5 (KeyboardWindow + WaveLineView)
    participant C as AsrkbSpeechClient (Binder IPC)
    participant V as VoiceKey ExternalSpeechPluginService
    participant G as libvkcore.so (Go ARM64 NEON)

    U->>F: 长按空格 (>=300ms)
    F->>F: 0ms 瞬出 ColorOS 风格语音覆层 (39柱蓝声波 + 弧面底栏)
    F->>C: startHoldSession()
    C->>V: bindService(com.voicekey.android/.plugin.ExternalSpeechPluginService)
    V->>G: startPcmSession() → 异步非阻塞返回 (~2ms)
    loop 每 200ms (16kHz PCM16, 6400B)
        C->>V: writePcm(sid, pcm)
        V-->>F: onAmplitude(rms) → 驱动 39 柱蓝色声波实时起伏
        V->>G: McAdams 脱敏 → NEON Opus → 豆包/千问双路 WS
        G-->>F: onPartial(text) → setComposingText() 实时现字
    end
    U->>F: 松开空格 (voice_input_tap_to_stop=false)
    C->>V: finishPcm(sid)
    G-->>F: onFinal(text) → finishComposing() + commitText() + 收起覆层
```

### 3.3 小企鹅侧最小补丁说明（`mobile/android/fcitx5-integration/`）
由于上游 `BryceWG/fcitx5-android-bibi-keyboard`（`0.1.3-2`）在 `AsrkbSpeechClient` 中硬编码了 `com.brycewg.asrkb(.pro)` 且自带的 `jaygoo.widget.wlv.WaveLineView` 视觉简陋，本仓库沉淀了**源码补丁 + 可复现打包脚本**：
- [`mobile/android/fcitx5-integration/fcitx5-bibi-voicekey-spacebar.patch`](../mobile/android/fcitx5-integration/fcitx5-bibi-voicekey-spacebar.patch)：源码级 diff（`<queries>` 新增 `com.voicekey.android`、`AsrkbSpeechClient` 候选列表将 VoiceKey 置于首位并保留 BiBi 自动回退）。
- [`mobile/android/fcitx5-integration/WaveLineView.java`](../mobile/android/fcitx5-integration/WaveLineView.java)：1:1 对齐 ColorOS 系统定制输入法（搜狗定制版）的硬件加速 `android.view.View`（标题、动态松手/点按副标题、39 根高斯对称蓝柱、底部柔光弧面拱顶与矢量麦克风呼吸光环、明暗主题自适配）。
- [`scripts/patch-fcitx5-voicekey.sh`](../scripts/patch-fcitx5-voicekey.sh)：对官方 `fcitx5-bibi` arm64 APK 执行零资源改动修补（不动 `resources.arsc` / `res/*` / `.so`，仅重编 `classes.dex` 与二进制 AXML `AndroidManifest.xml`，同步将 `showVoiceOverlay()` 初始可见性改为 `VISIBLE`、清除旧 `SurfaceView.getHolder()` 释放代码），最后执行 16KB `zipalign` 与签名校验。

---

## 4. 安全与工程红线（接手必守）

1. **零无障碍 / 零悬浮窗**：`mobile/android/app/src/main/AndroidManifest.xml` 仅申请 `INTERNET`、`RECORD_AUDIO`、`VIBRATE` 三项最小权限，**严禁引入 `AccessibilityService` 或 `SYSTEM_ALERT_WINDOW`**（荣耀银行/风控设备红线）。
2. **Release 包零测试后门**：
   - `ExternalSpeechPluginService` 的 `e2e_inject.wav` 注入与 `VoiceKeyImeService` 的 `ACTION_IME_TEST_WAV` 广播接收器均严格门禁在 `BuildConfig.DEBUG` 内；
   - `VoiceKeyDiagService` 在主 Manifest 固定为 `android:exported="false"`，仅通过 `app/src/debug/AndroidManifest.xml` 在 Debug 包开放。发布 Release 前务必用 `aapt2 dump xmltree` 核验。
3. **Android 16 16KB 页对齐硬门禁**：`libvkcore.so` 的全部 `LOAD` 段须为 `align 2**14`，最终 APK 须通过 `zipalign -c -P 16 -v 4`。
4. **零明文密钥入库**：切勿把 API Key、设备 PIN、测试账号或 Cookie 写入源码、提交记录或公开文档。

---

## 5. 真机实测基准（`RMX5010` · Android 16 / ColorOS 16 · `a477129`）

| 阶段 / 指标 | 初版（`wazero` WASM） | NEON 优化（`d4b450b`） | 异步预缓冲终版（`a477129`） | 改善幅度 |
|---|---|---|---|---|
| 引擎冷启 `init_ms` | — | `13 ms` | `13 ms` | 毫秒级 |
| `createSession` Binder 建会话阻塞 | — | `793 ms` | **`2 ms`** | **`-99.7%`** |
| `privacy_dual` 首字延迟（真机云端） | — | `828 ms` | **`516 ms`** | **`-37.7%`** |
| `privacy_dual` 总耗时（16kHz 中文测试） | `13,200 ms` | `2,111 ms` | **`1,910 ms`** | **`-85.5%`** |
| `fast_qwen` 首字 / 总耗时 | — | `594 ms / 1,809 ms` | **`596 ms / 1,805 ms`** | 稳定 <1.8s |
| `polish_dual` 首字 / 总耗时 | — | `— / 2,199 ms` | **`541 ms / 1,665 ms`** | `-24.3%` |
| 进程常驻内存 `TOTAL PSS` | `59.2 MB` | **`43.0 MB`** | **`~43 MB`** | `-27.4%` |
| 权限与安全检查 | 0 无障碍 / 0 悬浮窗 | 16KB PASS / 0 无障碍 | Release 0 后门 / 0 崩溃 | 全绿 |

---

## 6. 后续接手优化路线图（Backlog）

按投入产出比排列，供下一位接手者直接开工：

- **P0 · 自有签名源码分支替代小企鹅二进制补丁**：
  - 当前 `scripts/patch-fcitx5-voicekey.sh` 复用官方 `0.1.3-2` 发布包并做 smali/AXML 最小修补，单机可用但依赖原版字节码位置且需自有密钥重签。
  - 建议直接 fork `BryceWG/fcitx5-android-bibi-keyboard`，合入 `fcitx5-bibi-voicekey-spacebar.patch` 与 `WaveLineView.java` 并通过 GitHub Actions (`build-arm64.yml`) 用固定 Release Key 自动出包，彻底消除 smali 维护债。
- **P1 · 小企鹅原生层内嵌「出字后双路候选替换 / 撤回」轻条**：
  - 当前长按空格内嵌模式仅返回最终首选文本（`onFinal`），若需体验双路候选一键原位替换需切到独立 `VoiceKeyImeService`。
  - 可在 `IExternalSpeechService` / `ISpeechCallback` 扩展可选候选 JSON 回调，在小企鹅工具栏出字后短暂展示 3–5 秒的双路替换胶囊与撤回按钮。
- **P1 · 多设备推广（`OPD2401` 平板 / 荣耀 `AAK-AN00`）**：
  - 复用 [`mobile/android/README.md`](../mobile/android/README.md) 的备份→安装→CE/DE 双写偏好流程，适配横屏键盘高度（`35%`）并验证荣耀机型 0 无障碍银行兼容性。
- **P2 · Android CI 自动构建与签名流水线**：
  - 在 `.github/workflows/` 增加 Android Job：缓存 NDK + 静态 `libopus.a`，自动跑 `:app:testDebugUnitTest`、`:app:assembleRelease`、`zipalign -c -P 16` 与 `aapt2` 安全门禁校验。
