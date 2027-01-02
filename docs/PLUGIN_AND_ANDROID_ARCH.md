# VoiceKey-Go Composable Plugin-in-Plugin & Android Architecture

## 1. Layered Split (Zero Desktop Leakage)

| Layer | Packages | Platform Dependencies | Embeddable Target |
|---|---|---|---|
| **L1 · Pure-Go Core & DSP** | `internal/dsp`, `internal/vktypes`, `internal/opus` (`libopus.wasm` via `wazero`), `internal/pb`, `internal/jev`, `internal/providers` (9 cloud streaming engines), `internal/settings`, `internal/wasmhost`, `internal/pluginrt` | **None** (`CGO_ENABLED=0` compiles cleanly to `darwin/arm64`, `windows/amd64`, `linux/amd64`, `android/arm64`) | Desktop / Server / Android / iOS |
| **L2 · Plugin-in-Plugin Engine** | `pkg/vkplugin` (`PipelineProvider`, `ParallelProvider`, `FailoverProvider`, `OpenAIHTTPProvider`, `AudioPlugin` chain, `TextPlugin` chain) | **None** (re-exports `vktypes.Provider` so every composite node is itself a standard `Provider`) | Go SDK / Embedded Plugin |
| **L3 · Multi-Profile Runtime** | `pkg/vkprofile` (`Bundle`, `Profile`, recursive `NodeSpec` with cycle detection, `Engine`, `Engine.AsProvider()`) | **None** | Shared JSON Schema across Desktop CLI (`voicekey profile`) & Mobile |
| **L4 · Host Shells** | Desktop (`internal/audio`, `internal/platform`, `internal/ui`, `cmd/voicekey`) & Mobile (`mobile/vkcore` C/JNI `libvkcore.so`, `mobile/android` Dual-Mode Plugin + Voice IME) | OS-specific only at the outermost thin shell | macOS / Windows / Linux / Android 16 (16KB page aligned) |

## 2. "Plugin-in-Plugin" Composition Model

Every composite plugin implements `vkplugin.Provider` (accepting 16 kHz mono PCM16 and emitting `TranscriptEvent`):

- **Audio Plugin Chain (`AudioPlugin`)**: `LeadSilenceAudioPlugin` -> `GainAudioPlugin` -> `VoicePrivacyAudioPlugin` (McAdams + WSOLA pitch shift; auto-bypassed for `Kind == "offline"` providers) -> `ChainAudioPlugin`.
- **Composite ASR Trees (`NodeSpec`)**:
  - `provider`: built-in 9 cloud engines (`doubao`, `qwen`, `wetype`, `baidu`, `sogou`, `iflytek`, `chatterfly`, `qwenapp`, `bageshuo`), `openai:<name>` BYOK HTTP ASR, or external WASM plugins.
  - `parallel`: concurrent multi-channel fan-out with per-slot isolated `libopus.wasm` encoders + `CandidateSelector` (`primary` / `fastest` / `longest` / `jev`) + live `CandidateObserver`.
  - `failover`: ordered/rotating failover with mid-stream PCM replay buffer.
  - `pipeline`: nested local audio/text middleware around any child node.
  - `profile_ref`: embeds another Profile by ID as a child plugin (cycle-checked at parse & compile time).
- **Text Plugin Chain (`TextPlugin`)**: `HotwordTextPlugin` -> `PunctuationTextPlugin` -> `OpenAIPolishTextPlugin` (strict timeout + lossless fallback to raw ASR) -> `ChainTextPlugin`.

## 3. CLI & Android Build Commands

```bash
# Multi-profile CLI
voicekey profile list
voicekey profile init --file ./profiles.json
voicekey profile validate --file ./profiles.json
voicekey profile test --profile privacy_dual --wav ./sample_16k.wav --json

# Build 16KB-page-aligned Android arm64-v8a libvkcore.so (C ABI + JNI)
./scripts/build-android-core.sh

# Build Android Dual-Mode Plugin + Minimal Multi-Profile Voice IME APK
cd mobile/android && gradle :app:assembleDebug :app:testDebugUnitTest
```
