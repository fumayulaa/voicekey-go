package com.voicekey.android.ime

import android.annotation.SuppressLint
import android.content.Context
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.inputmethodservice.InputMethodService
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.VibrationEffect
import android.os.Vibrator
import android.os.VibratorManager
import android.text.TextUtils
import android.util.TypedValue
import android.view.Gravity
import android.view.KeyEvent
import android.view.MotionEvent
import android.view.View
import android.view.inputmethod.EditorInfo
import android.widget.Button
import android.widget.HorizontalScrollView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import com.voicekey.android.audio.PcmAudioRecorder
import com.voicekey.android.core.CandidateItem
import com.voicekey.android.core.CandidateSnapshot
import com.voicekey.android.core.SessionListener
import com.voicekey.android.core.VoiceKeyRuntime
import kotlin.math.abs

/**
 * Mode 2: Ergonomic, zero-accessibility Multi-Profile Voice-Only IME tuned for
 * high-DPI Android 16 phones (e.g. RMX5010 1264x2780 @ 560dpi).
 *
 * Key friction-reduction optimizations:
 *  - Proper dp/sp scaling + adaptive dark/light palette + rounded pill buttons
 *  - Dual input mode toggle: Hold-to-Talk (with slide-up-to-cancel + haptic cue) OR Tap-to-Talk
 *  - Optional Auto-Return toggle: automatically switches back to fcitx5 after final commit
 *  - Top Profile quick-switch chips (privacy_dual / fast_qwen / high_privacy_strong / polish_dual)
 *  - Dual-channel candidate bar (1-tap in-place swap between doubao / qwen results)
 *  - Micro-punctuation & edit row (， 。 ？ 换行 撤回上句 退格 切回键盘 发送)
 */
class VoiceKeyImeService : InputMethodService() {
    private val mainHandler = Handler(Looper.getMainLooper())
    private lateinit var recorder: PcmAudioRecorder

    private lateinit var profileBar: LinearLayout
    private lateinit var candidateBar: LinearLayout
    private lateinit var statusView: TextView
    private lateinit var levelBar: ProgressBar
    private lateinit var micButton: Button
    private lateinit var modeToggleBtn: Button
    private lateinit var autoReturnBtn: Button

    @Volatile
    private var activeSessionHandle: Long = 0L
    @Volatile
    private var isRecording: Boolean = false
    @Volatile
    private var slideCancelArmed: Boolean = false
    private var touchStartY: Float = 0f

    private var lastCommittedLength: Int = 0
    private var tapToTalkMode: Boolean = false
    private var autoReturnAfterCommit: Boolean = false

    private val prefs by lazy { getSharedPreferences("voicekey_ime_ux", Context.MODE_PRIVATE) }

    override fun onCreate() {
        super.onCreate()
        recorder = PcmAudioRecorder(this)
        tapToTalkMode = prefs.getBoolean("tap_to_talk", false)
        autoReturnAfterCommit = prefs.getBoolean("auto_return", false)
        VoiceKeyRuntime.ensureInitialized(this)
        VoiceKeyRuntime.prewarm(this)
    }

    private fun dp(v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP,
        v.toFloat(),
        resources.displayMetrics
    ).toInt()

    private fun isNightMode(): Boolean {
        val mask = resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK
        return mask == Configuration.UI_MODE_NIGHT_YES
    }

    private fun pillDrawable(bgColor: Int, radiusDp: Int = 14, strokeColor: Int = Color.TRANSPARENT): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(radiusDp).toFloat()
            setColor(bgColor)
            if (strokeColor != Color.TRANSPARENT) {
                setStroke(dp(1), strokeColor)
            }
        }
    }

    @SuppressLint("ClickableViewAccessibility")
    override fun onCreateInputView(): View {
        val dark = isNightMode()
        val bgSurface = if (dark) Color.parseColor("#14171D") else Color.parseColor("#F1F5F9")
        val bgCard = if (dark) Color.parseColor("#212630") else Color.parseColor("#E2E8F0")
        val fgPrimary = if (dark) Color.parseColor("#F8FAFC") else Color.parseColor("#0F172A")
        val fgMuted = if (dark) Color.parseColor("#94A3B8") else Color.parseColor("#475569")

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(12), dp(10), dp(12), dp(14))
            setBackgroundColor(bgSurface)
        }

        // Row 1: Multi-Profile quick-switch bar + UX mode toggles
        val topHeader = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        profileBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val profileScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
            addView(profileBar)
        }
        topHeader.addView(profileScroll, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))

        modeToggleBtn = makeSmallChip(if (tapToTalkMode) "点按" else "按住", bgCard, fgPrimary) {
            tapToTalkMode = !tapToTalkMode
            prefs.edit().putBoolean("tap_to_talk", tapToTalkMode).apply()
            modeToggleBtn.text = if (tapToTalkMode) "点按" else "按住"
            updateIdleMicLabel()
        }
        autoReturnBtn = makeSmallChip(if (autoReturnAfterCommit) "说完切回:开" else "说完切回:关", bgCard, fgPrimary) {
            autoReturnAfterCommit = !autoReturnAfterCommit
            prefs.edit().putBoolean("auto_return", autoReturnAfterCommit).apply()
            autoReturnBtn.text = if (autoReturnAfterCommit) "说完切回:开" else "说完切回:关"
        }
        topHeader.addView(modeToggleBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, dp(34)).apply { marginStart = dp(6) })
        topHeader.addView(autoReturnBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, dp(34)).apply { marginStart = dp(4) })
        root.addView(topHeader)

        // Row 2: Live dual-channel candidate quick-switch bar (doubao vs qwen)
        candidateBar = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(0, dp(6), 0, dp(2))
        }
        val candScroll = HorizontalScrollView(this).apply {
            isHorizontalScrollBarEnabled = false
            addView(candidateBar)
        }
        root.addView(candScroll)

        // Row 3: Live status & audio level meter
        statusView = TextView(this).apply {
            text = "零无障碍 · 本地声纹脱敏就绪"
            setTextColor(fgMuted)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.START
            setPadding(dp(4), dp(4), dp(4), dp(4))
        }
        root.addView(statusView)

        levelBar = ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal).apply {
            max = 100
            progress = 0
            visibility = View.INVISIBLE
        }
        root.addView(levelBar, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, dp(4)).apply {
            bottomMargin = dp(8)
        })

        // Row 4: Micro-punctuation & quick edit bar (avoid switching IME just for comma/newline/undo)
        val punctRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val quickItems: List<Pair<String, () -> Unit>> = listOf(
            "，" to { commitQuick("，") },
            "。" to { commitQuick("。") },
            "？" to { commitQuick("？") },
            "换行" to { commitQuick("\n") },
            "撤回上句" to { undoLastUtterance() },
            "⌫" to { currentInputConnection?.deleteSurroundingText(1, 0); Unit }
        )
        for ((label, action) in quickItems) {
            val weight = if (label == "撤回上句") 1.5f else 1f
            val b = makeSmallChip(label, bgCard, fgPrimary, action)
            punctRow.addView(b, LinearLayout.LayoutParams(0, dp(36), weight).apply {
                marginEnd = dp(4)
            })
        }
        root.addView(punctRow, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(10)
        })

        // Row 5: Main ergonomic action row: [切回键盘] [   大号语音键(按住/上滑取消/点按)   ] [发送]
        val mainRow = LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }

        val switchBackBtn = Button(this).apply {
            text = "⌨ 切回"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            setTextColor(fgPrimary)
            background = pillDrawable(bgCard, 16)
            isAllCaps = false
            setOnClickListener { switchBackToPreviousIme() }
        }

        micButton = Button(this).apply {
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16f)
            typeface = Typeface.DEFAULT_BOLD
            setTextColor(Color.WHITE)
            background = pillDrawable(Color.parseColor("#2563EB"), 22)
            isAllCaps = false
            setOnTouchListener { _, ev ->
                if (tapToTalkMode) {
                    if (ev.action == MotionEvent.ACTION_UP) {
                        if (isRecording) stopDictation() else startDictation()
                    }
                    true
                } else {
                    when (ev.action) {
                        MotionEvent.ACTION_DOWN -> {
                            touchStartY = ev.y
                            slideCancelArmed = false
                            startDictation()
                            true
                        }
                        MotionEvent.ACTION_MOVE -> {
                            if (isRecording) {
                                val deltaY = touchStartY - ev.y
                                val shouldCancel = deltaY > dp(52)
                                if (shouldCancel != slideCancelArmed) {
                                    slideCancelArmed = shouldCancel
                                    vibrateTick(12L)
                                    if (shouldCancel) {
                                        text = "松手取消本次语音"
                                        background = pillDrawable(Color.parseColor("#991B1B"), 22)
                                    } else {
                                        text = "正在听 · 上滑取消"
                                        background = pillDrawable(Color.parseColor("#DC2626"), 22)
                                    }
                                }
                            }
                            true
                        }
                        MotionEvent.ACTION_UP -> {
                            if (slideCancelArmed) {
                                cancelDictation()
                            } else {
                                stopDictation()
                            }
                            slideCancelArmed = false
                            true
                        }
                        MotionEvent.ACTION_CANCEL -> {
                            slideCancelArmed = false
                            cancelDictation()
                            true
                        }
                        else -> false
                    }
                }
            }
        }
        updateIdleMicLabel()

        val sendBtn = Button(this).apply {
            text = "发送 ↵"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            setTextColor(Color.WHITE)
            background = pillDrawable(Color.parseColor("#0F766E"), 16)
            isAllCaps = false
            setOnClickListener { triggerEditorActionOrEnter() }
        }

        mainRow.addView(switchBackBtn, LinearLayout.LayoutParams(dp(74), dp(58)).apply { marginEnd = dp(8) })
        mainRow.addView(micButton, LinearLayout.LayoutParams(0, dp(58), 1f).apply { marginEnd = dp(8) })
        mainRow.addView(sendBtn, LinearLayout.LayoutParams(dp(74), dp(58)))
        root.addView(mainRow)

        refreshProfiles()
        return root
    }

    override fun onStartInputView(info: EditorInfo?, restarting: Boolean) {
        super.onStartInputView(info, restarting)
        refreshProfiles()
        VoiceKeyRuntime.prewarm(this)
    }

    private fun updateIdleMicLabel() {
        if (!::micButton.isInitialized) return
        micButton.text = if (tapToTalkMode) "点按开始说话" else "按住说话 · 上滑取消"
        micButton.background = pillDrawable(Color.parseColor("#2563EB"), 22)
    }

    private fun refreshProfiles() {
        if (!::profileBar.isInitialized) return
        val dark = isNightMode()
        val inactiveBg = if (dark) Color.parseColor("#212630") else Color.parseColor("#E2E8F0")
        val inactiveFg = if (dark) Color.parseColor("#94A3B8") else Color.parseColor("#334155")
        val profiles = runCatching { VoiceKeyRuntime.listProfiles(this) }.getOrDefault(emptyList())
        profileBar.removeAllViews()
        for (p in profiles) {
            val shortName = p.name.substringBefore(" (").trim().ifBlank { p.id }
            val chip = Button(this).apply {
                text = if (p.active) "● $shortName" else shortName
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                isAllCaps = false
                setPadding(dp(10), 0, dp(10), 0)
                setTextColor(if (p.active) Color.WHITE else inactiveFg)
                background = pillDrawable(if (p.active) Color.parseColor("#0F766E") else inactiveBg, 14)
                setOnClickListener {
                    VoiceKeyRuntime.setActiveProfile(this@VoiceKeyImeService, p.id)
                    VoiceKeyRuntime.prewarm(this@VoiceKeyImeService, p.id)
                    statusView.text = "已切换配置：${p.name}"
                    refreshProfiles()
                }
            }
            profileBar.addView(chip, LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT,
                dp(34)
            ).apply { marginEnd = dp(6) })
        }
    }

    private fun refreshCandidates(cands: List<CandidateItem>) {
        candidateBar.removeAllViews()
        for (c in cands) {
            if (c.text.isBlank()) continue
            val label = "${c.providerId} ${c.latencyMs}ms · ${c.text.take(16)}"
            val chip = Button(this).apply {
                text = if (c.selected) "✓ $label" else label
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 11f)
                isAllCaps = false
                setPadding(dp(10), 0, dp(10), 0)
                setTextColor(Color.WHITE)
                background = pillDrawable(
                    if (c.selected) Color.parseColor("#1D4ED8") else Color.parseColor("#334155"),
                    12
                )
                setOnClickListener { replaceLastUtterance(c.text) }
            }
            candidateBar.addView(chip, LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT,
                dp(30)
            ).apply { marginEnd = dp(6) })
        }
    }

    private fun startDictation() {
        if (activeSessionHandle > 0L) return
        isRecording = true
        micButton.text = if (tapToTalkMode) "正在听 · 点击结束" else "正在听 · 上滑取消"
        micButton.background = pillDrawable(Color.parseColor("#DC2626"), 22)
        levelBar.visibility = View.VISIBLE
        levelBar.progress = 8
        statusView.text = "麦克风预热中..."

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
                        isRecording = false
                        levelBar.visibility = View.INVISIBLE
                        updateIdleMicLabel()
                        if (text.isNotEmpty()) {
                            currentInputConnection?.commitText(text, 1)
                            lastCommittedLength = text.length
                            statusView.text = "✓ [$providerId ${latencyMs}ms] $text"
                            vibrateTick(14L)
                            if (autoReturnAfterCommit) {
                                mainHandler.postDelayed({ switchBackToPreviousIme() }, 180L)
                            }
                        } else {
                            currentInputConnection?.finishComposingText()
                            statusView.text = "未检测到语音"
                        }
                    }
                }

                override fun onError(providerId: String, message: String) {
                    mainHandler.post {
                        activeSessionHandle = 0L
                        isRecording = false
                        levelBar.visibility = View.INVISIBLE
                        updateIdleMicLabel()
                        currentInputConnection?.finishComposingText()
                        statusView.text = "识别失败 ($providerId): $message"
                    }
                }
            }
        )
        if (sh <= 0L) {
            isRecording = false
            levelBar.visibility = View.INVISIBLE
            updateIdleMicLabel()
            statusView.text = "启动识别会话失败"
            return
        }
        activeSessionHandle = sh

        val started = recorder.start(
            onReady = { mainHandler.post { statusView.text = "正在录音..." } },
            onPcm = { bytes, len, amp ->
                VoiceKeyRuntime.pushPcm16(sh, bytes, 0, len)
                val pct = (amp * 100f).toInt().coerceIn(5, 100)
                mainHandler.post { levelBar.progress = pct }
            },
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
        isRecording = false
        recorder.stop()
        if (sh > 0L) {
            micButton.text = "定稿中..."
            micButton.background = pillDrawable(Color.parseColor("#D97706"), 22)
            Thread { VoiceKeyRuntime.finishSession(sh) }.start()
        }
    }

    private fun cancelDictation() {
        isRecording = false
        recorder.stop()
        val sh = activeSessionHandle
        activeSessionHandle = 0L
        if (sh > 0L) {
            VoiceKeyRuntime.cancelSession(sh)
        }
        currentInputConnection?.setComposingText("", 1)
        levelBar.visibility = View.INVISIBLE
        statusView.text = "已取消"
        updateIdleMicLabel()
    }

    private fun commitQuick(s: String) {
        currentInputConnection?.commitText(s, 1)
        lastCommittedLength = s.length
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
        statusView.text = "已替换为：$newText"
    }

    private fun triggerEditorActionOrEnter() {
        val ic = currentInputConnection ?: return
        val action = currentInputEditorInfo?.imeOptions?.and(EditorInfo.IME_MASK_ACTION) ?: EditorInfo.IME_ACTION_NONE
        if (action != EditorInfo.IME_ACTION_NONE && action != EditorInfo.IME_ACTION_UNSPECIFIED) {
            ic.performEditorAction(action)
        } else {
            ic.sendKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_ENTER))
            ic.sendKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_ENTER))
        }
    }

    private fun switchBackToPreviousIme() {
        if (!switchToPreviousInputMethod()) {
            switchToNextInputMethod(false)
        }
    }

    private fun makeSmallChip(label: String, bg: Int, fg: Int, onClick: () -> Unit): Button {
        return Button(this).apply {
            text = label
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
            setTextColor(fg)
            background = pillDrawable(bg, 12)
            isAllCaps = false
            minWidth = 0
            minimumWidth = 0
            setPadding(dp(8), 0, dp(8), 0)
            setOnClickListener { onClick() }
        }
    }

    private fun vibrateTick(ms: Long) {
        runCatching {
            val vib = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                getSystemService(VibratorManager::class.java)?.defaultVibrator
            } else {
                @Suppress("DEPRECATION")
                getSystemService(Vibrator::class.java)
            }
            vib?.vibrate(VibrationEffect.createOneShot(abs(ms), VibrationEffect.DEFAULT_AMPLITUDE))
        }
    }

    override fun onDestroy() {
        cancelDictation()
        super.onDestroy()
    }
}
