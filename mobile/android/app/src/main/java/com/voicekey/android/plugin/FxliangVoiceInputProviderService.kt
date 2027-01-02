package com.voicekey.android.plugin

import android.app.Service
import android.content.Intent
import android.os.Bundle
import android.os.IBinder
import com.voicekey.android.core.SessionListener
import com.voicekey.android.core.VoiceKeyRuntime
import org.fcitx.fcitx5.android.common.ipc.IVoiceInputCallback
import org.fcitx.fcitx5.android.common.ipc.IVoiceInputProvider
import java.util.concurrent.atomic.AtomicLong

/**
 * Mode 1A: Exposes VoiceKey's multi-profile nested plugin engine as a standard
 * fcitx5-android (fxliang IPC) Voice Input Provider plugin.
 *
 * Host keyboards push 16 kHz mono PCM16 frames via feedAudio(), and VoiceKey
 * transparently runs its configured AudioPlugins (McAdams anonymizer) ->
 * WASM Opus/PCM framing -> Parallel/Failover ASR -> TextPlugins (hotwords/polish).
 */
class FxliangVoiceInputProviderService : Service() {
    @Volatile
    private var configuredProfileId: String = ""
    private val activeSessionHandle = AtomicLong(0L)

    private val binder = object : IVoiceInputProvider.Stub() {
        override fun isAvailable(): Boolean {
            return VoiceKeyRuntime.ensureInitialized(this@FxliangVoiceInputProviderService) > 0L
        }

        override fun getPreferredConfig(): Bundle = Bundle().apply {
            putInt("sampleRate", 16000)
            putInt("bitsPerSample", 16)
            putInt("channels", 1)
            putInt("silenceMs", 1500)
            putString("language", "zh-CN")
        }

        override fun configure(config: Bundle?) {
            val profile = config?.getString("profileId")?.trim().orEmpty()
            if (profile.isNotEmpty()) {
                configuredProfileId = profile
            }
        }

        override fun startSession(callback: IVoiceInputCallback?) {
            cancelCurrent()
            val sh = VoiceKeyRuntime.startSession(
                context = this@FxliangVoiceInputProviderService,
                profileId = configuredProfileId,
                sessionId = "fcitx5-${System.currentTimeMillis()}",
                listener = object : SessionListener {
                    override fun onPartial(providerId: String, text: String) {
                        runCatching { callback?.onPartialResult(text) }
                    }

                    override fun onFinal(providerId: String, text: String, latencyMs: Long) {
                        activeSessionHandle.set(0L)
                        runCatching {
                            callback?.onSegmentFinal(text)
                            callback?.onSessionEnded()
                        }
                    }

                    override fun onError(providerId: String, message: String) {
                        activeSessionHandle.set(0L)
                        runCatching {
                            callback?.onError(3, message)
                            callback?.onSessionEnded()
                        }
                    }
                }
            )
            if (sh > 0L) {
                activeSessionHandle.set(sh)
                runCatching { callback?.onReady() }
            } else {
                runCatching { callback?.onError(1, "VoiceKey engine failed to start session") }
            }
        }

        override fun feedAudio(pcm: ByteArray?, offset: Int, len: Int, ptsMs: Long) {
            val sh = activeSessionHandle.get()
            if (sh <= 0L || pcm == null || len <= 0) return
            VoiceKeyRuntime.pushPcm16(sh, pcm, offset, len)
        }

        override fun endStream() {
            val sh = activeSessionHandle.getAndSet(0L)
            if (sh > 0L) {
                Thread { VoiceKeyRuntime.finishSession(sh) }.start()
            }
        }

        override fun stopSession() = endStream()

        override fun cancelSession() = cancelCurrent()
    }

    private fun cancelCurrent() {
        val prev = activeSessionHandle.getAndSet(0L)
        if (prev > 0L) {
            VoiceKeyRuntime.cancelSession(prev)
        }
    }

    override fun onBind(intent: Intent?): IBinder = binder

    override fun onDestroy() {
        cancelCurrent()
        super.onDestroy()
    }
}
