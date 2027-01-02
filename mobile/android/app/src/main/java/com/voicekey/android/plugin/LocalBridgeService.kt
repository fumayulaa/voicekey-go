package com.voicekey.android.plugin

import android.app.Service
import android.content.Intent
import android.os.IBinder
import android.util.Log
import com.voicekey.android.core.VoiceKeyRuntime

/**
 * Lightweight passive service hosting the 127.0.0.1:18766 Go loopback WS/HTTP bridge
 * for official zero-fork Xime (.xipk) plugins.
 *
 * Strictly zero WakeLock, zero ForegroundService microphone lock, zero idle timers,
 * and not exported to third-party apps.
 */
class LocalBridgeService : Service() {
    companion object {
        private const val TAG = "VoiceKeyBridge"
    }

    override fun onCreate() {
        super.onCreate()
        Thread({
            runCatching {
                val bound = VoiceKeyRuntime.ensureLocalBridgeStarted(this)
                Log.i(TAG, "LocalBridgeService ready on $bound")
            }.onFailure { err ->
                Log.e(TAG, "LocalBridgeService init failed", err)
            }
        }, "vk-bridge-svc").apply { isDaemon = true }.start()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        return START_STICKY
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onDestroy() {
        VoiceKeyRuntime.stopLocalBridge()
        super.onDestroy()
    }
}
