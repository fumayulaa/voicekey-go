# Xime v3.8.1+ 纯插件已迁至独立单源仓库维护

官方原版 [`Xime v3.8.1+`](https://github.com/ximeiorg/Xime) 的 `.xipk` 纯插件（`voicekey-asr` / `voicekey-panel`）、带超时护栏的真机验证探针（`bridge-probe`）、ColorOS 16 / MagicOS 10 一键防冻结脚本、GitHub Actions CI 与 Release 安装包已独立拆分至专属仓库维护：

- **独立插件与运维仓库（SSOT）**：[`https://github.com/fumayulaa/xime-voicekey`](https://github.com/fumayulaa/xime-voicekey)
- **本仓库（`fumayulaa/voicekey-go`）职责**：仅维护底层 Pure-Go 语音引擎、`pkg/vkbridge` 本机回环 WS/HTTP 服务（`127.0.0.1:18766`）与 `VoiceKey` Android APK。

后续开发、测试、发版与双机防冻结部署请直接前往 [`fumayulaa/xime-voicekey`](https://github.com/fumayulaa/xime-voicekey)。
