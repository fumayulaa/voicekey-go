package com.voicekey.android.plugin

import android.app.Service
import android.content.Intent
import android.os.IBinder
import com.brycewg.asrkb.aidl.IExternalSpeechService
import com.brycewg.asrkb.aidl.ISpeechCallback
import com.brycewg.asrkb.aidl.SpeechConfig
import com.voicekey.android.audio.PcmAudioRecorder
import com.voicekey.android.core.SessionListener
import com.voicekey.android.core.VoiceKeyRuntime
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger

/**
 * Mode 1B: Implements the wire-compatible IExternalSpeechService AIDL plugin contract
 * supporting both keyboard-side PCM push (startPcmSession/writePcm/finishPcm) and
 * plugin-side microphone capture (startSession/stopSession).
 *
 * SpeechConfig.vendorId selects a VoiceKey Profile ID (blank uses the active profile).
 */
class ExternalSpeechPluginService : Service() {
    private val nextSessionId = AtomicInteger(1)
    private val sessions = ConcurrentHashMap<Int, BoundSession>()

    private data class BoundSession(
        val id: Int,
        val nativeHandle: Long,
        val callback: ISpeechCallback?,
        val recorder: PcmAudioRecorder? = null
    )

    private val binder = object : IExternalSpeechService.Stub() {
        override fun startSession(config: SpeechConfig?, callback: ISpeechCallback?): Int {
            return createSession(config, callback, pushPcmOnly = false)
        }

        override fun startPcmSession(config: SpeechConfig?, callback: ISpeechCallback?): Int {
            return createSession(config, callback, pushPcmOnly = true)
        }

        override fun writePcm(sessionId: Int, pcm: ByteArray?, sampleRate: Int, channels: Int) {
            if (pcm == null || pcm.isEmpty() || sampleRate != 16000 || channels != 1) return
            val bs = sessions[sessionId] ?: return
            VoiceKeyRuntime.pushPcm16(bs.nativeHandle, pcm, 0, pcm.size)
        }

        override fun finishPcm(sessionId: Int) = stopSession(sessionId)

        override fun stopSession(sessionId: Int) {
            val bs = sessions.remove(sessionId) ?: return
            bs.recorder?.stop()
            runCatching { bs.callback?.onState(sessionId, 2, "processing") }
            Thread { VoiceKeyRuntime.finishSession(bs.nativeHandle) }.start()
        }

        override fun cancelSession(sessionId: Int) {
            val bs = sessions.remove(sessionId) ?: return
            bs.recorder?.stop()
            VoiceKeyRuntime.cancelSession(bs.nativeHandle)
            runCatching { bs.callback?.onState(sessionId, 0, "idle") }
        }

        override fun isRecording(sessionId: Int): Boolean = sessions.containsKey(sessionId)
        override fun isAnyRecording(): Boolean = sessions.isNotEmpty()
        override fun getVersion(): String = "voicekey-go-1.0.8"
        override fun getInputRequirements(sessionId: Int): Int = 0

        override fun setInputContext(
            sessionId: Int,
            generation: Long,
            inputType: Int,
            imeOptions: Int,
            beforeCursor: String?,
            afterCursor: String?
        ): Boolean = true

        override fun reportEdit(
            sessionId: Int,
            generation: Long,
            beforeCursor: String?,
            afterCursor: String?,
            reason: String?
        ): Boolean = true
    }

    private fun createSession(
        config: SpeechConfig?,
        callback: ISpeechCallback?,
        pushPcmOnly: Boolean
    ): Int {
        val sid = nextSessionId.getAndIncrement()
        val profileId = config?.vendorId?.trim().orEmpty()
        val sh = VoiceKeyRuntime.startSession(
            context = this,
            profileId = profileId,
            sessionId = config?.sessionTag ?: "aidl-$sid",
            listener = object : SessionListener {
                override fun onPartial(providerId: String, text: String) {
                    runCatching { callback?.onPartial(sid, text) }
                }

                override fun onFinal(providerId: String, text: String, latencyMs: Long) {
                    sessions.remove(sid)?.recorder?.stop()
                    runCatching {
                        callback?.onFinal(sid, text)
                        callback?.onState(sid, 0, "idle")
                    }
                }

                override fun onError(providerId: String, message: String) {
                    sessions.remove(sid)?.recorder?.stop()
                    runCatching {
                        callback?.onError(sid, -1, message)
                        callback?.onState(sid, 3, message)
                    }
                }
            }
        )
        if (sh <= 0L) return -3

        var rec: PcmAudioRecorder? = null
        if (!pushPcmOnly) {
            val r = PcmAudioRecorder(this)
            val ok = r.start(
                onReady = { runCatching { callback?.onState(sid, 1, "recording") } },
                onPcm = { bytes, len, amp ->
                    VoiceKeyRuntime.pushPcm16(sh, bytes, 0, len)
                    runCatching { callback?.onAmplitude(sid, amp) }
                },
                onError = { err ->
                    sessions.remove(sid)
                    VoiceKeyRuntime.cancelSession(sh)
                    runCatching { callback?.onError(sid, -4, err) }
                }
            )
            if (!ok) {
                VoiceKeyRuntime.cancelSession(sh)
                return -4
            }
            rec = r
        } else {
            runCatching { callback?.onState(sid, 1, "recording") }
        }

        sessions[sid] = BoundSession(sid, sh, callback, rec)
        return sid
    }

    override fun onBind(intent: Intent?): IBinder = binder

    override fun onDestroy() {
        sessions.values.forEach {
            it.recorder?.stop()
            VoiceKeyRuntime.cancelSession(it.nativeHandle)
        }
        sessions.clear()
        super.onDestroy()
    }
}
