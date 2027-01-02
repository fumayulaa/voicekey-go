package com.voicekey.android.core

import android.app.Service
import android.content.Intent
import android.os.IBinder
import android.os.SystemClock
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/**
 * Headless on-device diagnostic runner invoked via ADB/root:
 *   am startservice -n com.voicekey.android/.core.VoiceKeyDiagService \
 *     --es wav /data/local/tmp/vk_test_16k.wav \
 *     --es profiles privacy_dual,fast_qwen,high_privacy_strong,polish_dual \
 *     --es out /sdcard/Android/data/com.voicekey.android/files/diag_result.json
 *
 * Exercises the exact real Android ART + JNI libvkcore.so + Go multi-profile nested
 * plugin stack on the physical device's network without waking Display 0.
 */
class VoiceKeyDiagService : Service() {
    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val wavPath = intent?.getStringExtra("wav") ?: ""
        val profilesCsv = intent?.getStringExtra("profiles") ?: "privacy_dual,fast_qwen,polish_dual"
        val outPath = intent?.getStringExtra("out") ?: File(filesDir, "diag_result.json").absolutePath

        Thread({
            val report = JSONObject()
            val tBoot0 = SystemClock.elapsedRealtime()
            try {
                val handle = VoiceKeyRuntime.ensureInitialized(this)
                report.put("engine_handle", handle)
                report.put("init_ms", SystemClock.elapsedRealtime() - tBoot0)
                val listed = VoiceKeyRuntime.listProfiles(this)
                report.put("profiles_count", listed.size)

                val pcm = readWavPcm16(File(wavPath))
                report.put("wav_pcm_bytes", pcm.size)

                val results = JSONArray()
                for (rawId in profilesCsv.split(",")) {
                    val pid = rawId.trim()
                    if (pid.isEmpty()) continue
                    results.put(runOneProfile(pid, pcm))
                }
                report.put("runs", results)
                report.put("ok", true)
            } catch (t: Throwable) {
                report.put("ok", false)
                report.put("error", "${t.javaClass.simpleName}: ${t.message}")
            } finally {
                runCatching {
                    val f = File(outPath)
                    f.parentFile?.mkdirs()
                    f.writeText(report.toString(2))
                }
                stopSelf(startId)
            }
        }, "vk-on-device-diag").start()

        return START_NOT_STICKY
    }

    private fun runOneProfile(profileId: String, pcm: ByteArray): JSONObject {
        val obj = JSONObject().put("profile", profileId)
        val latch = CountDownLatch(1)
        val t0 = SystemClock.elapsedRealtime()
        var firstPartialMs = 0L
        var partials = 0
        var finalProvider = ""
        var finalText = ""
        var errMsg = ""
        val candsArr = JSONArray()

        val sh = VoiceKeyRuntime.startSession(
            context = this,
            profileId = profileId,
            sessionId = "rmx-diag-$profileId-$t0",
            listener = object : SessionListener {
                override fun onPartial(providerId: String, text: String) {
                    partials++
                    if (firstPartialMs == 0L && text.isNotBlank()) {
                        firstPartialMs = SystemClock.elapsedRealtime() - t0
                    }
                }

                override fun onCandidates(snapshot: CandidateSnapshot) {
                    if (snapshot.final) {
                        for (c in snapshot.candidates) {
                            candsArr.put(
                                JSONObject()
                                    .put("provider_id", c.providerId)
                                    .put("text", c.text)
                                    .put("latency_ms", c.latencyMs)
                                    .put("err", c.err)
                                    .put("selected", c.selected)
                            )
                        }
                    }
                }

                override fun onFinal(providerId: String, text: String, latencyMs: Long) {
                    finalProvider = providerId
                    finalText = text
                    latch.countDown()
                }

                override fun onError(providerId: String, message: String) {
                    finalProvider = providerId
                    errMsg = message
                    latch.countDown()
                }
            }
        )

        if (sh <= 0L) {
            return obj.put("ok", false).put("error", "nativeStartSession returned $sh")
        }

        // Stream 40ms chunks (1280 bytes) with realistic 20ms pacing
        val chunk = 1280
        var off = 0
        while (off < pcm.size) {
            val len = minOf(chunk, pcm.size - off)
            VoiceKeyRuntime.pushPcm16(sh, pcm, off, len)
            off += len
            SystemClock.sleep(15L)
        }
        VoiceKeyRuntime.finishSession(sh)
        val completed = latch.await(20, TimeUnit.SECONDS)

        obj.put("ok", completed && errMsg.isEmpty() && finalText.isNotBlank())
        obj.put("provider", finalProvider)
        obj.put("text", finalText)
        obj.put("error", errMsg)
        obj.put("elapsed_ms", SystemClock.elapsedRealtime() - t0)
        obj.put("first_partial_ms", firstPartialMs)
        obj.put("partials", partials)
        obj.put("candidates", candsArr)
        return obj
    }

    private fun readWavPcm16(f: File): ByteArray {
        val raw = f.readBytes()
        require(raw.size >= 44 && String(raw, 0, 4) == "RIFF" && String(raw, 8, 4) == "WAVE") {
            "invalid WAV file: ${f.absolutePath}"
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
                val end = minOf(pos + len, raw.size)
                return raw.copyOfRange(pos, end)
            }
            pos += len + (len % 2)
        }
        error("WAV missing data chunk")
    }
}
