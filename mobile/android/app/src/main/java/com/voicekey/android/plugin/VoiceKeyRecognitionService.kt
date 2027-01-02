package com.voicekey.android.plugin

import android.content.Intent
import android.os.Bundle
import android.speech.RecognitionService
import android.speech.SpeechRecognizer
import com.voicekey.android.audio.PcmAudioRecorder
import com.voicekey.android.core.SessionListener
import com.voicekey.android.core.VoiceKeyRuntime
import java.util.concurrent.ConcurrentHashMap

/**
 * Mode 1C: Standard Android RecognitionService so any app or keyboard using the
 * system voice_recognition_service contract can invoke VoiceKey directly.
 */
class VoiceKeyRecognitionService : RecognitionService() {
    private data class ActiveRec(val handle: Long, val recorder: PcmAudioRecorder)
    private val active = ConcurrentHashMap<Callback, ActiveRec>()

    override fun onStartListening(recognizerIntent: Intent?, listener: Callback?) {
        if (listener == null) return
        val profileId = recognizerIntent?.getStringExtra("voicekey_profile_id").orEmpty()
        val sh = VoiceKeyRuntime.startSession(
            context = this,
            profileId = profileId,
            sessionId = "rec-${System.currentTimeMillis()}",
            listener = object : SessionListener {
                override fun onPartial(providerId: String, text: String) {
                    val b = Bundle().apply {
                        putStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION, arrayListOf(text))
                    }
                    runCatching { listener.partialResults(b) }
                }

                override fun onFinal(providerId: String, text: String, latencyMs: Long) {
                    active.remove(listener)?.recorder?.stop()
                    val b = Bundle().apply {
                        putStringArrayList(SpeechRecognizer.RESULTS_RECOGNITION, arrayListOf(text))
                    }
                    runCatching { listener.results(b) }
                }

                override fun onError(providerId: String, message: String) {
                    active.remove(listener)?.recorder?.stop()
                    runCatching { listener.error(SpeechRecognizer.ERROR_NETWORK) }
                }
            }
        )
        if (sh <= 0L) {
            runCatching { listener.error(SpeechRecognizer.ERROR_CLIENT) }
            return
        }
        val rec = PcmAudioRecorder(this)
        val ok = rec.start(
            onReady = { runCatching { listener.readyForSpeech(Bundle()) } },
            onPcm = { bytes, len, amp ->
                VoiceKeyRuntime.pushPcm16(sh, bytes, 0, len)
                runCatching { listener.rmsChanged(amp * 10f) }
            },
            onError = {
                active.remove(listener)
                VoiceKeyRuntime.cancelSession(sh)
                runCatching { listener.error(SpeechRecognizer.ERROR_AUDIO) }
            }
        )
        if (!ok) {
            VoiceKeyRuntime.cancelSession(sh)
            runCatching { listener.error(SpeechRecognizer.ERROR_AUDIO) }
            return
        }
        active[listener] = ActiveRec(sh, rec)
    }

    override fun onStopListening(listener: Callback?) {
        if (listener == null) return
        val rec = active.remove(listener) ?: return
        rec.recorder.stop()
        Thread { VoiceKeyRuntime.finishSession(rec.handle) }.start()
    }

    override fun onCancel(listener: Callback?) {
        if (listener == null) return
        val rec = active.remove(listener) ?: return
        rec.recorder.stop()
        VoiceKeyRuntime.cancelSession(rec.handle)
    }
}
