package com.voicekey.android.audio

import android.annotation.SuppressLint
import android.content.Context
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaRecorder
import android.os.Build
import android.os.VibrationEffect
import android.os.Vibrator
import android.os.VibratorManager
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.math.sqrt

/**
 * 16 kHz mono PCM16 AudioRecord wrapper with mic-ready haptic cue and
 * normalized RMS amplitude reporting.
 */
class PcmAudioRecorder(private val context: Context) {
    private val running = AtomicBoolean(false)
    private var thread: Thread? = null

    @SuppressLint("MissingPermission")
    fun start(
        onReady: () -> Unit,
        onPcm: (ByteArray, Int, Float) -> Unit,
        onError: (String) -> Unit
    ): Boolean {
        if (!running.compareAndSet(false, true)) return false

        val sampleRate = 16000
        val minBuf = AudioRecord.getMinBufferSize(
            sampleRate,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT
        ).coerceAtLeast(3200)
        // 40 ms chunk (640 samples = 1280 bytes) balances low latency & low JNI call rate.
        val chunkBytes = 1280

        val recorder = try {
            AudioRecord(
                MediaRecorder.AudioSource.VOICE_RECOGNITION,
                sampleRate,
                AudioFormat.CHANNEL_IN_MONO,
                AudioFormat.ENCODING_PCM_16BIT,
                minBuf * 2
            )
        } catch (e: Throwable) {
            running.set(false)
            onError("AudioRecord init failed: ${e.message}")
            return false
        }

        if (recorder.state != AudioRecord.STATE_INITIALIZED) {
            recorder.release()
            running.set(false)
            onError("AudioRecord not initialized (check RECORD_AUDIO permission)")
            return false
        }

        thread = Thread({
            val buf = ByteArray(chunkBytes)
            try {
                recorder.startRecording()
                vibrateShort()
                onReady()
                while (running.get()) {
                    val n = recorder.read(buf, 0, buf.size)
                    if (n > 0) {
                        val copy = buf.copyOf(n)
                        val amp = computeNormalizedRms(copy, n)
                        onPcm(copy, n, amp)
                    } else if (n < 0) {
                        onError("AudioRecord read error: $n")
                        break
                    }
                }
            } catch (t: Throwable) {
                if (running.get()) {
                    onError("Audio capture error: ${t.message}")
                }
            } finally {
                runCatching { recorder.stop() }
                runCatching { recorder.release() }
                running.set(false)
            }
        }, "vk-pcm-recorder").apply { start() }

        return true
    }

    fun stop() {
        running.set(false)
        runCatching { thread?.join(400) }
        thread = null
    }

    fun isRunning(): Boolean = running.get()

    private fun vibrateShort() {
        runCatching {
            val vib = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                context.getSystemService(VibratorManager::class.java)?.defaultVibrator
            } else {
                @Suppress("DEPRECATION")
                context.getSystemService(Vibrator::class.java)
            }
            vib?.vibrate(VibrationEffect.createOneShot(18L, VibrationEffect.DEFAULT_AMPLITUDE))
        }
    }

    private fun computeNormalizedRms(bytes: ByteArray, len: Int): Float {
        val samples = len / 2
        if (samples <= 0) return 0f
        var sumSq = 0.0
        for (i in 0 until samples) {
            val lo = bytes[i * 2].toInt() and 0xFF
            val hi = bytes[i * 2 + 1].toInt()
            val s = ((hi shl 8) or lo).toShort().toDouble() / 32768.0
            sumSq += s * s
        }
        val rms = sqrt(sumSq / samples)
        return (rms * 4.5).toFloat().coerceIn(0f, 1f)
    }
}
