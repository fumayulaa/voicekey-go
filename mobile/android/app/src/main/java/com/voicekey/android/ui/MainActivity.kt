package com.voicekey.android.ui

import android.Manifest
import android.app.Activity
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Bundle
import android.provider.Settings
import android.view.MotionEvent
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import com.voicekey.android.audio.PcmAudioRecorder
import com.voicekey.android.core.CandidateSnapshot
import com.voicekey.android.core.SessionListener
import com.voicekey.android.core.VoiceKeyRuntime

/**
 * Multi-Profile configuration, JSON validator, and on-device live microphone test UI.
 */
class MainActivity : Activity() {
    private lateinit var statusText: TextView
    private lateinit var profileListBox: LinearLayout
    private lateinit var jsonEditor: EditText
    private lateinit var recorder: PcmAudioRecorder

    @Volatile
    private var testSessionHandle: Long = 0L

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        recorder = PcmAudioRecorder(this)
        VoiceKeyRuntime.ensureInitialized(this)

        if (checkSelfPermission(Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(arrayOf(Manifest.permission.RECORD_AUDIO), 1001)
        }

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(32, 32, 32, 32)
        }

        root.addView(TextView(this).apply {
            text = "VoiceKey Android · 插件套插件多配置中心"
            textSize = 18f
        })

        statusText = TextView(this).apply {
            text = "零无障碍 · 零悬浮球 · 16KB 页对齐 Go Core 就绪"
            textSize = 13f
            setPadding(0, 12, 0, 16)
        }
        root.addView(statusText)

        // Real scratchpad EditText for immediate IME/voice ergonomics verification
        root.addView(EditText(this).apply {
            hint = "点此测试语音输入与小企鹅一键互切..."
            minLines = 2
            textSize = 14f
        })

        // Open Android IME settings
        root.addView(Button(this).apply {
            text = "打开系统输入法设置（启用 VoiceKey 语音面板）"
            setOnClickListener { startActivity(Intent(Settings.ACTION_INPUT_METHOD_SETTINGS)) }
        })

        // Hold-to-test live microphone against active multi-profile pipeline
        root.addView(Button(this).apply {
            text = "按住实机录音测试当前 Profile"
            setOnTouchListener { _, ev ->
                when (ev.action) {
                    MotionEvent.ACTION_DOWN -> { startLiveTest(); true }
                    MotionEvent.ACTION_UP -> { stopLiveTest(); true }
                    MotionEvent.ACTION_CANCEL -> { cancelLiveTest(); true }
                    else -> false
                }
            }
        })

        root.addView(TextView(this).apply {
            text = "语音配置方案 (Profiles)："
            textSize = 15f
            setPadding(0, 20, 0, 8)
        })
        profileListBox = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        root.addView(profileListBox)

        root.addView(TextView(this).apply {
            text = "多配置插件树 JSON（支持 provider / parallel / failover / pipeline / profile_ref）："
            textSize = 14f
            setPadding(0, 20, 0, 8)
        })
        jsonEditor = EditText(this).apply {
            textSize = 11f
            minLines = 10
            setText(VoiceKeyRuntime.getBundleJson(this@MainActivity))
        }
        root.addView(jsonEditor)

        root.addView(Button(this).apply {
            text = "校验并热更新多配置 JSON"
            setOnClickListener {
                val err = VoiceKeyRuntime.applyBundleJson(this@MainActivity, jsonEditor.text.toString())
                if (err == null) {
                    statusText.text = "✓ 配置校验通过并已热更新"
                    refreshProfileButtons()
                } else {
                    statusText.text = "✗ 配置校验失败：$err"
                }
            }
        })

        refreshProfileButtons()
        setContentView(ScrollView(this).apply { addView(root) })
    }

    private fun refreshProfileButtons() {
        profileListBox.removeAllViews()
        for (p in VoiceKeyRuntime.listProfiles(this)) {
            profileListBox.addView(Button(this).apply {
                text = (if (p.active) "✓ [当前] " else "○ ") + "${p.name} (${p.id})"
                setOnClickListener {
                    VoiceKeyRuntime.setActiveProfile(this@MainActivity, p.id)
                    statusText.text = "已切换 Profile: ${p.name}"
                    jsonEditor.setText(VoiceKeyRuntime.getBundleJson(this@MainActivity))
                    refreshProfileButtons()
                }
            })
        }
    }

    private fun startLiveTest() {
        if (testSessionHandle > 0L) return
        statusText.text = "正在启动多通道识别..."
        val sh = VoiceKeyRuntime.startSession(
            context = this,
            profileId = "",
            sessionId = "self-test-${System.currentTimeMillis()}",
            listener = object : SessionListener {
                override fun onPartial(providerId: String, text: String) {
                    runOnUiThread { statusText.text = "实时 [$providerId]: $text" }
                }
                override fun onCandidates(snapshot: CandidateSnapshot) {
                    if (snapshot.final) {
                        val summary = snapshot.candidates.joinToString("\n") {
                            val mark = if (it.selected) "*" else " "
                            "$mark [${it.providerId} ${it.latencyMs}ms] ${it.text.ifBlank { it.err }}"
                        }
                        runOnUiThread { statusText.text = "多路候选结果：\n$summary" }
                    }
                }
                override fun onFinal(providerId: String, text: String, latencyMs: Long) {
                    testSessionHandle = 0L
                    runOnUiThread { statusText.text = "定稿 [$providerId ${latencyMs}ms]: $text" }
                }
                override fun onError(providerId: String, message: String) {
                    testSessionHandle = 0L
                    runOnUiThread { statusText.text = "失败 [$providerId]: $message" }
                }
            }
        )
        if (sh <= 0L) {
            statusText.text = "会话启动失败"
            return
        }
        testSessionHandle = sh
        recorder.start(
            onReady = { runOnUiThread { statusText.text = "请说话..." } },
            onPcm = { bytes, len, _ -> VoiceKeyRuntime.pushPcm16(sh, bytes, 0, len) },
            onError = { err -> runOnUiThread { statusText.text = err; cancelLiveTest() } }
        )
    }

    private fun stopLiveTest() {
        recorder.stop()
        val sh = testSessionHandle
        if (sh > 0L) {
            Thread { VoiceKeyRuntime.finishSession(sh) }.start()
        }
    }

    private fun cancelLiveTest() {
        recorder.stop()
        val sh = testSessionHandle
        testSessionHandle = 0L
        if (sh > 0L) VoiceKeyRuntime.cancelSession(sh)
    }
}
