# VoiceKey Xime v3.8.1 纯插件套件（零改宿主源码）

本目录收录官方原版 [`Xime v3.8.1+`](https://github.com/ximeiorg/Xime) 的两个纯 `.xipk` v2 TypeScript 插件，配合 `VoiceKey Android` 内置的本机零耗电回环桥接（`127.0.0.1:18766` + 强制 Token 鉴权），实现零 Fork、可随时跟随官方升级的完整语音输入体验：

| 插件目录 | 插件 ID | 类型 | 能力与职责 |
|---|---|---|---|
| `voicekey-asr/` | `com.voicekey.xime.plugin.asr` | `speech` | 接入 Xime 原厂长按空格 `400ms` 语音与 16 频段频谱面板；直推裸 `16kHz/16bit/mono PCM` 到 `ws://127.0.0.1:18766/v1/ws`（带 `X-VoiceKey-Token`，无二次 gzip），流式回传 `partial`/`final` |
| `voicekey-panel/` | `com.voicekey.xime.plugin.panel` | `tool` (`display: direct`) | 工具栏一键热切 Profile（`fast_qwen` 单路省电 vs `privacy_dual` 双路主力）+ 展示上一句豆包/千问双路候选，点选即原位替换上屏 |

## 构建、单测与打包（`xipm`）

使用 `ximeiorg/Xime` 官方 `xipm` CLI（v0.2.0+）：

```bash
for p in voicekey-asr voicekey-panel; do
  xipm build "plugins/xime/$p" --out ./build/xipk-js
  xipm test  "plugins/xime/$p" --out ./build/xipk-js
  xipm pack  "plugins/xime/$p" --out ./build/xipk-js --release-dir ./build/xipk-release
done
```

## 真机热安装（官方原版 Xime v3.8.1 Release）

1. 在 Xime `设置 → 关于` 连续点击设备信息 7 次解锁并开启「插件开发模式」（或直接在插件中心导入 `.xipk` 文件）。
2. 安装插件包：
   ```bash
   xipm -s <device-serial> install ./build/xipk-release/voicekey-asr-1.0.0.xipk
   xipm -s <device-serial> install ./build/xipk-release/voicekey-panel-1.0.0.xipk
   ```
3. 打开 VoiceKey App 首页点击「复制本机回环 Token」，分别粘贴到 Xime 两个插件设置的「本机回环 Token」栏，并在插件中心一次性授权 `127.0.0.1` 网络访问。
4. 在 Xime `设置 → 语音输入` 中关闭本地离线识别、选中「VoiceKey 双路语音」；在工具栏启用「VoiceKey 面板」。
