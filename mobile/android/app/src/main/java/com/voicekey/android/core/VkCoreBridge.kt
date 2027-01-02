package com.voicekey.android.core

import android.content.Context
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.security.SecureRandom
import java.util.concurrent.ConcurrentHashMap

data class ProfileSummary(
    val id: String,
    val name: String,
    val description: String,
    val tags: List<String>,
    val active: Boolean
)

data class CandidateItem(
    val providerId: String,
    val name: String,
    val text: String,
    val latencyMs: Long,
    val err: String,
    val selected: Boolean
)

data class CandidateSnapshot(
    val final: Boolean,
    val candidates: List<CandidateItem>
)

interface SessionListener {
    fun onPartial(providerId: String, text: String) {}
    fun onCandidates(snapshot: CandidateSnapshot) {}
    fun onFinal(providerId: String, text: String, latencyMs: Long) {}
    fun onError(providerId: String, message: String) {}
    fun onState(state: String) {}
}

/**
 * Pure Kotlin parsers kept free of Android JNI static-init so JVM unit tests
 * can test them directly without libvkcore.so.
 */
object VkCorePayloadParser {
    fun parseProfiles(json: String): List<ProfileSummary> {
        val arr = JSONArray(json.ifBlank { "[]" })
        val out = ArrayList<ProfileSummary>(arr.length())
        for (i in 0 until arr.length()) {
            val obj = arr.optJSONObject(i) ?: continue
            val tagsArr = obj.optJSONArray("tags")
            val tags = ArrayList<String>()
            if (tagsArr != null) {
                for (j in 0 until tagsArr.length()) {
                    tags.add(tagsArr.optString(j))
                }
            }
            out.add(
                ProfileSummary(
                    id = obj.optString("id"),
                    name = obj.optString("name", obj.optString("id")),
                    description = obj.optString("description"),
                    tags = tags,
                    active = obj.optBoolean("active", false)
                )
            )
        }
        return out
    }

    fun parseCandidates(payloadJson: String): CandidateSnapshot {
        val root = JSONObject(payloadJson.ifBlank { "{}" })
        val isFinal = root.optBoolean("final", false)
        val arr = root.optJSONArray("candidates") ?: JSONArray()
        val list = ArrayList<CandidateItem>(arr.length())
        for (i in 0 until arr.length()) {
            val obj = arr.optJSONObject(i) ?: continue
            list.add(
                CandidateItem(
                    providerId = obj.optString("provider_id"),
                    name = obj.optString("name", obj.optString("provider_id")),
                    text = obj.optString("text"),
                    latencyMs = obj.optLong("latency_ms", 0L),
                    err = obj.optString("err"),
                    selected = obj.optBoolean("selected", false)
                )
            )
        }
        return CandidateSnapshot(final = isFinal, candidates = list)
    }

    fun parseLatencyMs(payloadJson: String): Long {
        if (payloadJson.isBlank()) return 0L
        return runCatching { JSONObject(payloadJson).optLong("latency_ms", 0L) }.getOrDefault(0L)
    }
}

/**
 * Direct JNI bridge to Go's libvkcore.so (mobile/vkcore).
 * Method names and signatures must match jni_android.c exactly.
 */
object VkCoreBridge {
    const val EVENT_PARTIAL = 0
    const val EVENT_FINAL = 1
    const val EVENT_ERROR = 2
    const val EVENT_CANDIDATES = 3
    const val EVENT_STATE = 4

    private val listeners = ConcurrentHashMap<Long, SessionListener>()

    init {
        System.loadLibrary("vkcore")
    }

    @JvmStatic
    external fun nativeCreateEngine(dataDir: String, profilesJson: String): Long

    @JvmStatic
    external fun nativeCloseEngine(engineHandle: Long)

    @JvmStatic
    external fun nativeApplyProfiles(engineHandle: Long, profilesJson: String): String?

    @JvmStatic
    external fun nativeListProfiles(engineHandle: Long): String

    @JvmStatic
    external fun nativeGetBundle(engineHandle: Long): String

    @JvmStatic
    external fun nativeSetActiveProfile(engineHandle: Long, profileId: String): String?

    @JvmStatic
    external fun nativePrewarm(engineHandle: Long, profileId: String): String?

    @JvmStatic
    external fun nativeStartSession(engineHandle: Long, profileId: String, sessionId: String): Long

    @JvmStatic
    external fun nativePushPcm16(sessionHandle: Long, pcm: ByteArray, offset: Int, length: Int): Int

    @JvmStatic
    external fun nativeFinishSession(sessionHandle: Long): Int

    @JvmStatic
    external fun nativeCancelSession(sessionHandle: Long): Int

    @JvmStatic
    external fun nativeStartLocalBridge(engineHandle: Long, addr: String, token: String): String

    @JvmStatic
    external fun nativeStopLocalBridge(engineHandle: Long): Int

    @JvmStatic
    external fun nativeLocalBridgeStatus(engineHandle: Long): String

    fun registerListener(sessionHandle: Long, listener: SessionListener) {
        listeners[sessionHandle] = listener
    }

    fun unregisterListener(sessionHandle: Long) {
        listeners.remove(sessionHandle)
    }

    /** Called from Go worker threads via jni_android.c (JNI_OnLoad cached method ID). */
    @JvmStatic
    fun onNativeEvent(
        sessionHandle: Long,
        kind: Int,
        providerId: String,
        text: String,
        payloadJson: String
    ) {
        val cb = listeners[sessionHandle] ?: return
        when (kind) {
            EVENT_PARTIAL -> cb.onPartial(providerId, text)
            EVENT_FINAL -> {
                cb.onFinal(providerId, text, VkCorePayloadParser.parseLatencyMs(payloadJson))
                listeners.remove(sessionHandle)
            }
            EVENT_ERROR -> {
                cb.onError(providerId, text)
                listeners.remove(sessionHandle)
            }
            EVENT_CANDIDATES -> {
                runCatching { VkCorePayloadParser.parseCandidates(payloadJson) }
                    .onSuccess { cb.onCandidates(it) }
            }
            EVENT_STATE -> cb.onState(text)
        }
    }
}

/**
 * Process-wide singleton managing the embedded Go multi-profile VoiceKey engine
 * shared by the AIDL plugin services, minimal Voice IME, and configuration Activity.
 */
object VoiceKeyRuntime {
    const val DEFAULT_BRIDGE_PORT = 18766
    const val DEFAULT_BRIDGE_ADDR = "127.0.0.1:$DEFAULT_BRIDGE_PORT"

    @Volatile
    private var engineHandle: Long = 0L
    @Volatile
    private var bridgeAddr: String = ""
    private lateinit var dataDir: File

    @Synchronized
    fun ensureInitialized(context: Context): Long {
        if (engineHandle != 0L) return engineHandle
        dataDir = File(context.applicationContext.filesDir, "voicekey").apply { mkdirs() }
        val profFile = File(dataDir, "profiles.json")
        val initialJson = if (profFile.exists()) profFile.readText() else ""
        engineHandle = VkCoreBridge.nativeCreateEngine(dataDir.absolutePath, initialJson)
        if (engineHandle == 0L && initialJson.isNotEmpty()) {
            // Fall back to default bundle if persisted profiles.json was corrupted.
            engineHandle = VkCoreBridge.nativeCreateEngine(dataDir.absolutePath, "")
        }
        return engineHandle
    }

    fun listProfiles(context: Context): List<ProfileSummary> {
        val h = ensureInitialized(context)
        return VkCorePayloadParser.parseProfiles(VkCoreBridge.nativeListProfiles(h))
    }

    fun getBundleJson(context: Context): String {
        val h = ensureInitialized(context)
        return VkCoreBridge.nativeGetBundle(h)
    }

    fun applyBundleJson(context: Context, json: String): String? {
        val h = ensureInitialized(context)
        val err = VkCoreBridge.nativeApplyProfiles(h, json)
        if (err == null) {
            File(dataDir, "profiles.json").writeText(VkCoreBridge.nativeGetBundle(h))
        }
        return err
    }

    fun setActiveProfile(context: Context, profileId: String): String? {
        val h = ensureInitialized(context)
        val err = VkCoreBridge.nativeSetActiveProfile(h, profileId)
        if (err == null) {
            File(dataDir, "profiles.json").writeText(VkCoreBridge.nativeGetBundle(h))
        }
        return err
    }

    fun prewarm(context: Context, profileId: String = "") {
        val h = ensureInitialized(context)
        Thread { VkCoreBridge.nativePrewarm(h, profileId) }.start()
    }

    fun startSession(
        context: Context,
        profileId: String,
        sessionId: String,
        listener: SessionListener
    ): Long {
        val h = ensureInitialized(context)
        val sh = VkCoreBridge.nativeStartSession(h, profileId, sessionId)
        if (sh > 0L) {
            VkCoreBridge.registerListener(sh, listener)
        }
        return sh
    }

    fun pushPcm16(sessionHandle: Long, pcm: ByteArray, offset: Int = 0, length: Int = pcm.size): Int {
        if (sessionHandle <= 0L) return -1
        return VkCoreBridge.nativePushPcm16(sessionHandle, pcm, offset, length)
    }

    fun finishSession(sessionHandle: Long): Int {
        if (sessionHandle <= 0L) return -1
        return VkCoreBridge.nativeFinishSession(sessionHandle)
    }

    fun cancelSession(sessionHandle: Long): Int {
        if (sessionHandle <= 0L) return 0
        VkCoreBridge.unregisterListener(sessionHandle)
        return VkCoreBridge.nativeCancelSession(sessionHandle)
    }

    @Synchronized
    fun getOrCreateBridgeToken(context: Context): String {
        val dir = File(context.applicationContext.filesDir, "voicekey").apply { mkdirs() }
        val tokFile = File(dir, "bridge_token")
        if (tokFile.isFile) {
            val existing = runCatching { tokFile.readText().trim() }.getOrDefault("")
            if (existing.length >= 32) return existing
        }
        val bytes = ByteArray(32)
        SecureRandom().nextBytes(bytes)
        val hex = buildString(64) {
            for (b in bytes) {
                append(String.format("%02x", b.toInt() and 0xFF))
            }
        }
        val tmp = File(dir, "bridge_token.tmp")
        tmp.writeText("$hex\n")
        tmp.setReadable(false, false)
        tmp.setReadable(true, true)
        tmp.setWritable(false, false)
        tmp.setWritable(true, true)
        if (!tmp.renameTo(tokFile)) {
            tokFile.writeText("$hex\n")
            tmp.delete()
        }
        tokFile.setReadable(false, false)
        tokFile.setReadable(true, true)
        tokFile.setWritable(false, false)
        tokFile.setWritable(true, true)
        return hex
    }

    @Synchronized
    fun ensureLocalBridgeStarted(context: Context, port: Int = DEFAULT_BRIDGE_PORT): String {
        if (bridgeAddr.isNotEmpty()) return bridgeAddr
        val h = ensureInitialized(context)
        if (h == 0L) return ""
        val token = getOrCreateBridgeToken(context)
        val addr = "127.0.0.1:$port"
        val bound = VkCoreBridge.nativeStartLocalBridge(h, addr, token)
        if (bound.isNotEmpty()) {
            bridgeAddr = bound
        }
        return bridgeAddr
    }

    @Synchronized
    fun stopLocalBridge() {
        val h = engineHandle
        if (h != 0L && bridgeAddr.isNotEmpty()) {
            VkCoreBridge.nativeStopLocalBridge(h)
        }
        bridgeAddr = ""
    }

    fun getLocalBridgeStatusJson(): String {
        val h = engineHandle
        if (h == 0L) return """{"running":false}"""
        return VkCoreBridge.nativeLocalBridgeStatus(h)
    }

    fun getLocalBridgeAddr(): String = bridgeAddr
}
