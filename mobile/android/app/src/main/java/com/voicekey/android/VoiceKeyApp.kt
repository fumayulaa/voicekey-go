package com.voicekey.android

import android.app.Application
import android.util.Log
import com.voicekey.android.core.VoiceKeyRuntime

/**
 * Application entry point that ensures the zero-idle-power loopback WS/HTTP bridge
 * (127.0.0.1:18766) is listening passively via Go netpoll whenever the VoiceKey
 * process is alive — with zero WakeLocks, zero timers, and zero cloud connections.
 */
class VoiceKeyApp : Application() {
    override fun onCreate() {
        super.onCreate()
        Thread({
            runCatching {
                val bound = VoiceKeyRuntime.ensureLocalBridgeStarted(this)
                Log.i("VoiceKeyBridge", "Passive loopback bridge listening on $bound (0 WakeLock, 0 timer)")
            }.onFailure { err ->
                Log.e("VoiceKeyBridge", "Failed to start passive loopback bridge", err)
            }
        }, "vk-bridge-init").apply { isDaemon = true }.start()
    }
}
