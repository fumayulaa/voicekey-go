package com.voicekey.android.plugin

import android.app.Service
import android.content.Intent
import android.os.IBinder
import android.os.SystemClock
import android.util.Log
import com.brycewg.asrkb.aidl.IExternalSpeechService
import com.brycewg.asrkb.aidl.ISpeechCallback
import com.brycewg.asrkb.aidl.SpeechConfig
import com.voicekey.android.BuildConfig
import com.voicekey.android.audio.PcmAudioRecorder
import com.voicekey.android.core.SessionListener
import com.voicekey.android.core.VoiceKeyRuntime
import java.io.File
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger
import kotlin.math.min
import kotlin.math.sqrt

/**
 * Mode 1B: Implements the wire-compatible IExternalSpeechService AIDL plugin contract
 * supporting both keyboard-side PCM push (startPcmSession/writePcm/finishPcm) and
 * plugin-side microphone capture (startSession/stopSession).
 *
 * SpeechConfig.vendorId selects a VoiceKey Profile ID (blank uses the active profile).
 */
class ExternalSpeechPluginService : Service() {
    companion object {
        private const val TAG = "VoiceKeyAIDL"
        private const val E2E_INJECT_FILENAME = "e2e_inject.wav"
    }

    private val nextSessionId = AtomicInteger(1)
    private val sessions = ConcurrentHashMap<Int, BoundSession>()

    private data class BoundSession(
        val id: Int,
        val nativeHandle: Long,
        val callback: ISpeechCallback?,
        val createdAtMs: Long,
        val recorder: PcmAudioRecorder? = null,
        val injectPcm: ByteArray? = null,
        var injectOffset: Int = 0,
        var pushedBytes: Long = 0L,
        var smoothedAmp: Float = 0.08f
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
            val frame = if (bs.injectPcm != null) {
                nextInjectedSlice(bs, pcm.size)
            } else {
                pcm
            }
            if (bs.pushedBytes == 0L) {
                val firstFrameMs = SystemClock.elapsedRealtime() - bs.createdAtMs
                Log.i(TAG, "writePcm first frame sid=$sessionId bytes=${frame.size} firstFrameMs=$firstFrameMs injected=${bs.injectPcm != null}")
            }
            bs.pushedBytes += frame.size
            val rawAmp = computePcm16Amplitude(frame, 0, frame.size)
            // Fast attack / smooth release envelope for fluid keyboard equalizer bars
            val alpha = if (rawAmp > bs.smoothedAmp) 0.65f else 0.35f
            bs.smoothedAmp = (bs.smoothedAmp * (1f - alpha) + rawAmp * alpha).coerceIn(0.06f, 1.0f)
            runCatching { bs.callback?.onAmplitude(sessionId, bs.smoothedAmp) }
            VoiceKeyRuntime.pushPcm16(bs.nativeHandle, frame, 0, frame.size)
        }

        override fun finishPcm(sessionId: Int) = stopSession(sessionId)

        override fun stopSession(sessionId: Int) {
            val bs = sessions.remove(sessionId) ?: return
            bs.recorder?.stop()
            Log.i(TAG, "stopSession sid=$sessionId pushedBytes=${bs.pushedBytes}")
            runCatching { bs.callback?.onState(sessionId, 2, "processing") }
            Thread {
                // If an E2E WAV fixture is active and caller stopped early, flush remaining speech bytes.
                if (bs.injectPcm != null && bs.injectOffset < bs.injectPcm.size) {
                    val rem = bs.injectPcm.size - bs.injectOffset
                    VoiceKeyRuntime.pushPcm16(bs.nativeHandle, bs.injectPcm, bs.injectOffset, rem)
                    bs.injectOffset = bs.injectPcm.size
                }
                VoiceKeyRuntime.finishSession(bs.nativeHandle)
            }.start()
        }

        override fun cancelSession(sessionId: Int) {
            val bs = sessions.remove(sessionId) ?: return
            bs.recorder?.stop()
            Log.i(TAG, "cancelSession sid=$sessionId")
            VoiceKeyRuntime.cancelSession(bs.nativeHandle)
            runCatching { bs.callback?.onState(sessionId, 0, "idle") }
        }

        override fun isRecording(sessionId: Int): Boolean = sessions.containsKey(sessionId)
        override fun isAnyRecording(): Boolean = sessions.isNotEmpty()
        override fun getVersion(): String = "voicekey-go-1.0.9"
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
        val t0 = SystemClock.elapsedRealtime()
        val sid = nextSessionId.getAndIncrement()
        val profileId = config?.vendorId?.trim().orEmpty()
        Log.i(TAG, "createSession sid=$sid pushPcmOnly=$pushPcmOnly profile='${profileId.ifEmpty { "<active>" }}'")
        val sh = VoiceKeyRuntime.startSession(
            context = this,
            profileId = profileId,
            sessionId = config?.sessionTag ?: "aidl-$sid",
            listener = object : SessionListener {
                override fun onPartial(providerId: String, text: String) {
                    Log.i(TAG, "onPartial sid=$sid provider=$providerId len=${text.length}")
                    runCatching { callback?.onPartial(sid, text) }
                }

                override fun onFinal(providerId: String, text: String, latencyMs: Long) {
                    sessions.remove(sid)?.recorder?.stop()
                    Log.i(TAG, "onFinal sid=$sid provider=$providerId latencyMs=$latencyMs text='$text'")
                    runCatching {
                        callback?.onFinal(sid, text)
                        callback?.onState(sid, 0, "idle")
                    }
                }

                override fun onError(providerId: String, message: String) {
                    sessions.remove(sid)?.recorder?.stop()
                    Log.w(TAG, "onError sid=$sid provider=$providerId msg=$message")
                    runCatching {
                        callback?.onError(sid, -1, message)
                        callback?.onState(sid, 3, message)
                    }
                }
            }
        )
        if (sh <= 0L) {
            Log.e(TAG, "nativeStartSession failed sid=$sid sh=$sh")
            return -3
        }

        val injectPcm = if (BuildConfig.DEBUG && pushPcmOnly) loadOptionalInjectWav() else null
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

        val readyMs = SystemClock.elapsedRealtime() - t0
        Log.i(TAG, "createSession ready sid=$sid readyMs=$readyMs")
        sessions[sid] = BoundSession(sid, sh, callback, t0, rec, injectPcm)
        return sid
    }

    private fun nextInjectedSlice(bs: BoundSession, requestedBytes: Int): ByteArray {
        val src = bs.injectPcm ?: return ByteArray(requestedBytes)
        val out = ByteArray(requestedBytes)
        if (bs.injectOffset < src.size) {
            val n = min(requestedBytes, src.size - bs.injectOffset)
            System.arraycopy(src, bs.injectOffset, out, 0, n)
            bs.injectOffset += n
        }
        return out
    }

    private fun loadOptionalInjectWav(): ByteArray? {
        if (!BuildConfig.DEBUG) return null
        val f = File(getExternalFilesDir(null) ?: return null, E2E_INJECT_FILENAME)
        if (!f.isFile || !f.canRead()) return null
        return runCatching {
            val raw = f.readBytes()
            if (raw.size < 44 || String(raw, 0, 4) != "RIFF" || String(raw, 8, 4) != "WAVE") {
                return@runCatching null
            }
            var pos = 12
            while (pos + 8 <= raw.size) {
                val id = String(raw, pos, 4)
                val len = (raw[pos + 4].toInt() and 0xFF) or
                    ((raw[pos + 5].toInt() and 0xFF) shl 8) or
                    ((raw[pos + 6].toInt() and 0xFF) shl 16) or
                    ((raw[pos + 7].toInt() and 0xFF) shl 24)
                pos += 8
                if (id == "data") {
                    val end = min(pos + len, raw.size)
                    return@runCatching raw.copyOfRange(pos, end)
                }
                pos += len + (len % 2)
            }
            null
        }.getOrNull()
    }

    private fun computePcm16Amplitude(pcm: ByteArray, offset: Int, len: Int): Float {
        val samples = len / 2
        if (samples <= 0) return 0f
        var sumSq = 0.0
        var i = offset
        val end = offset + samples * 2
        while (i < end) {
            val lo = pcm[i].toInt() and 0xFF
            val hi = pcm[i + 1].toInt()
            val s = (hi shl 8) or lo
            sumSq += (s * s).toDouble()
            i += 2
        }
        val rms = sqrt(sumSq / samples)
        // Map typical speech RMS (500..12000) smoothly into 0.08..1.0 for keyboard WaveformView
        return (rms / 9000.0).toFloat().coerceIn(0.06f, 1.0f)
    }

    override fun onBind(intent: Intent?): IBinder {
        Log.i(TAG, "onBind action=${intent?.action}")
        VoiceKeyRuntime.ensureInitialized(this)
        VoiceKeyRuntime.prewarm(this)
        return binder
    }

    override fun onDestroy() {
        sessions.values.forEach {
            it.recorder?.stop()
            VoiceKeyRuntime.cancelSession(it.nativeHandle)
        }
        sessions.clear()
        super.onDestroy()
    }
}
