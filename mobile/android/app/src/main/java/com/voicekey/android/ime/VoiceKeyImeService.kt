package com.voicekey.android.ime

import android.annotation.SuppressLint
import android.graphics.Color
import android.inputmethodservice.InputMethodService
import android.os.Handler
import android.os.Looper
import android.view.Gravity
import android.view.MotionEvent
import android.view.View
import android.widget.Button
import android.widget.HorizontalScrollView
import android.widget.LinearLayout
import android.widget.TextView
import com.voicekey.android.audio.PcmAudioRecorder
import com.voicekey.android.core.CandidateItem
import com.voicekey.android.core.CandidateSnapshot
import com.voicekey.android.core.SessionListener
import com.voicekey.android.core.VoiceKeyRuntime

/**
 * Mode 2: Ultra-minimal, zero-accessibility Multi-Profile Voice-Only IME.
 *
 * Designed specifically to eliminate daily dictation friction without maintaining
 * a full pinyin keyboard:
 *  - Top horizontal bar: 1-tap Profile switcher (e.g., 双路隐私 / 极速单路 / 强脱敏 / 润色)
 *  - Candidate bar: 1-tap in-place replacement between parallel channels (e.g., doubao vs qwen)
 *  - Center: Large Hold-to-Talk button with haptic mic-ready feedback & live status
 *  - Bottom: Undo last utterance (3s frictionless fix), Clear, and 1-tap Switch Back to Fcitx5
 */
class VoiceKeyImeService : InputMethodService() {
    private val mainHandler = Handler(Looper.getMainLooper())
    private lateinit var recorder: PcmAudioRecorder

    private lateinit var profileBar: LinearLayout
    private lateinit var candidateBar: LinearLayout
    private lateinit var statusView: TextView
    private lateinit var micButton: Button

    @Volatile
    private var activeSessionHandle: Long = 0L
    private var lastCommittedLength: Int = 0
    private var lastCandidates: List<CandidateItem> = emptyList()

    override fun onCreate() {
        super.onCreate()
        recorder = PcmAudioRecorder(this)
        VoiceKeyRuntime.ensureInitialized(this)
        VoiceKeyRuntime.prewarm(this)
    }

    @SuppressLint("ClickableViewAccessibility")
    override fun onCreateInputView(): View {
        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(24, 18, 24, 24)
            setBackgroundColor(Color.parseColor("#181A1F"))
        }

        // 1. Multi-Profile quick-switch bar
        profileBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val profileScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
            addView(profileBar)
        }
        root.addView(profileScroll)

        // 2. Dual-channel candidate quick-switch bar (replace committed text in 1 tap)
        candidateBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 10, 0, 8)
        }
        val candScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
            addView(candidateBar)
        }
        root.addView(candScroll)

        // 3. Status / partial preview
        statusView = TextView(this).apply {
            text = "按住下方说话（零无障碍 · 本地声纹脱敏）"
            setTextColor(Color.parseColor("#CBD5E1"))
            textSize = 13f
            maxLines = 2
            setPadding(6, 4, 6, 12)
        }
        root.addView(statusView)

        // 4. Big Hold-to-Talk button
        micButton = Button(this).apply {
            text = "按住说话"
            textSize = 18f
            setTextColor(Color.WHITE)
            setBackgroundColor(Color.parseColor("#2563EB"))
            minimumHeight = 160
            setOnTouchListener { _, ev ->
                when (ev.action) {
                    MotionEvent.ACTION_DOWN -> {
                        startDictation()
                        true
                    }
                    MotionEvent.ACTION_UP -> {
                        stopDictation()
                        true
                    }
                    MotionEvent.ACTION_CANCEL -> {
                        cancelDictation()
                        true
                    }
                    else -> false
                }
            }
        }
        root.addView(micButton)

        // 5. Bottom action row: Undo last utterance | Backspace | Switch back to previous IME
        val bottomRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, 14, 0, 0)
        }
        val undoBtn = makeActionButton("撤回上句") { undoLastUtterance() }
        val delBtn = makeActionButton("删字") { currentInputConnection?.deleteSurroundingText(1, 0) }
        val switchBtn = makeActionButton("切回键盘") {
            if (!switchToPreviousInputMethod()) {
                switchToNextInputMethod(false)
            }
        }
        bottomRow.addView(undoBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        bottomRow.addView(delBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        bottomRow.addView(switchBtn, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
        root.addView(bottomRow)

        refreshProfiles()
        return root
    }

    override fun onStartInputView(info: android.view.inputmethod.EditorInfo?, restarting: Boolean) {
        super.onStartInputView(info, restarting)
        refreshProfiles()
        VoiceKeyRuntime.prewarm(this)
    }

    private fun refreshProfiles() {
        if (!::profileBar.isInitialized) return
        val profiles = runCatching { VoiceKeyRuntime.listProfiles(this) }.getOrDefault(emptyList())
        profileBar.removeAllViews()
        for (p in profiles) {
            val chip = Button(this).apply {
                text = if (p.active) "● ${p.name}" else p.name
                textSize = 12f
                setTextColor(if (p.active) Color.WHITE else Color.parseColor("#94A3B8"))
                setBackgroundColor(if (p.active) Color.parseColor("#0F766E") else Color.parseColor("#2A2E37"))
                setOnClickListener {
                    VoiceKeyRuntime.setActiveProfile(this@VoiceKeyImeService, p.id)
                    VoiceKeyRuntime.prewarm(this@VoiceKeyImeService, p.id)
                    refreshProfiles()
                }
            }
            val lp = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { marginEnd = 10 }
            profileBar.addView(chip, lp)
        }
    }

    private fun refreshCandidates(cands: List<CandidateItem>) {
        lastCandidates = cands
        candidateBar.removeAllViews()
        for (c in cands) {
            if (c.text.isBlank()) continue
            val label = "${c.providerId} (${c.latencyMs}ms): ${c.text.take(14)}"
            val chip = Button(this).apply {
                text = if (c.selected) "✓ $label" else label
                textSize = 11f
                setTextColor(Color.WHITE)
                setBackgroundColor(if (c.selected) Color.parseColor("#1D4ED8") else Color.parseColor("#334155"))
                setOnClickListener { replaceLastUtterance(c.text) }
            }
            val lp = LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { marginEnd = 8 }
            candidateBar.addView(chip, lp)
        }
    }

    private fun startDictation() {
        if (activeSessionHandle > 0L) return
        micButton.text = "正在听..."
        micButton.setBackgroundColor(Color.parseColor("#DC2626"))
        statusView.text = "麦克风就绪中..."

        val sh = VoiceKeyRuntime.startSession(
            context = this,
            profileId = "",
            sessionId = "ime-${System.currentTimeMillis()}",
            listener = object : SessionListener {
                override fun onPartial(providerId: String, text: String) {
                    mainHandler.post {
                        statusView.text = "[$providerId] $text"
                        currentInputConnection?.setComposingText(text, 1)
                    }
                }

                override fun onCandidates(snapshot: CandidateSnapshot) {
                    if (snapshot.final) {
                        mainHandler.post { refreshCandidates(snapshot.candidates) }
                    }
                }

                override fun onFinal(providerId: String, text: String, latencyMs: Long) {
                    mainHandler.post {
                        activeSessionHandle = 0L
                        micButton.text = "按住说话"
                        micButton.setBackgroundColor(Color.parseColor("#2563EB"))
                        if (text.isNotEmpty()) {
                            currentInputConnection?.commitText(text, 1)
                            lastCommittedLength = text.length
                            statusView.text = "✓ [$providerId ${latencyMs}ms] $text"
                        } else {
                            currentInputConnection?.finishComposingText()
                            statusView.text = "未检测到语音"
                        }
                    }
                }

                override fun onError(providerId: String, message: String) {
                    mainHandler.post {
                        activeSessionHandle = 0L
                        micButton.text = "按住说话"
                        micButton.setBackgroundColor(Color.parseColor("#2563EB"))
                        currentInputConnection?.finishComposingText()
                        statusView.text = "错误 ($providerId): $message"
                    }
                }
            }
        )
        if (sh <= 0L) {
            micButton.text = "按住说话"
            micButton.setBackgroundColor(Color.parseColor("#2563EB"))
            statusView.text = "启动识别会话失败"
            return
        }
        activeSessionHandle = sh

        val started = recorder.start(
            onReady = { mainHandler.post { statusView.text = "正在录音..." } },
            onPcm = { bytes, len, _ -> VoiceKeyRuntime.pushPcm16(sh, bytes, 0, len) },
            onError = { err ->
                mainHandler.post {
                    statusView.text = err
                    cancelDictation()
                }
            }
        )
        if (!started) {
            cancelDictation()
        }
    }

    private fun stopDictation() {
        val sh = activeSessionHandle
        recorder.stop()
        if (sh > 0L) {
            micButton.text = "识别定稿中..."
            micButton.setBackgroundColor(Color.parseColor("#D97706"))
            Thread { VoiceKeyRuntime.finishSession(sh) }.start()
        }
    }

    private fun cancelDictation() {
        recorder.stop()
        val sh = activeSessionHandle
        activeSessionHandle = 0L
        if (sh > 0L) {
            VoiceKeyRuntime.cancelSession(sh)
        }
        currentInputConnection?.setComposingText("", 1)
        micButton.text = "按住说话"
        micButton.setBackgroundColor(Color.parseColor("#2563EB"))
    }

    private fun undoLastUtterance() {
        if (lastCommittedLength > 0) {
            currentInputConnection?.deleteSurroundingText(lastCommittedLength, 0)
            lastCommittedLength = 0
            statusView.text = "已撤回上一句"
        }
    }

    private fun replaceLastUtterance(newText: String) {
        val ic = currentInputConnection ?: return
        if (lastCommittedLength > 0) {
            ic.deleteSurroundingText(lastCommittedLength, 0)
        }
        ic.commitText(newText, 1)
        lastCommittedLength = newText.length
        statusView.text = "已替换为: $newText"
    }

    private fun makeActionButton(label: String, onClick: () -> Unit): Button = Button(this).apply {
        text = label
        textSize = 12f
        setTextColor(Color.parseColor("#E2E8F0"))
        setBackgroundColor(Color.parseColor("#2A2E37"))
        setOnClickListener { onClick() }
    }

    override fun onDestroy() {
        cancelDictation()
        super.onDestroy()
    }
}
