package com.voicekey.android.ime

import android.annotation.SuppressLint
import android.content.Context
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.VibrationEffect
import android.os.Vibrator
import android.os.VibratorManager
import android.text.TextUtils
import android.util.TypedValue
import android.view.Gravity
import android.view.MotionEvent
import android.view.View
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
 * Host abstraction implemented by both VoiceKeyImeService (real InputConnection)
 * and MainActivity's live interactive panel preview (EditText).
 */
interface VoicePanelHost {
    fun onComposingText(text: String)
    fun onCommitText(text: String)
    fun onFinishComposing()
    fun onDeleteBackward(count: Int)
    fun onSendAction()
    fun onSwitchBackKeyboard()
    fun onProfileChanged(profileId: String, profileName: String) {}
}

/**
 * Shared ergonomic VoiceKey Voice Panel rendered at native dp/sp scale.
 *
 * 5-row one-thumb layout:
 *  Row 1: Full-width horizontal Profile quick-switch pill bar
 *  Row 2: Live status + audio meter + dual-channel candidate quick-swap pills
 *  Row 3: Micro-punctuation & edit row (， 。 ？ 换行 撤回上句 ⌫)
 *  Row 4: Primary action row ([⌨ 键盘]  [按住说话 · 上滑取消]  [发送 ↵])
 *  Row 5: Compact footer toggles ([模式: 按住/点按] · [说完切回: 关/开] · 隐私标记)
 */
@SuppressLint("ViewConstructor")
class VoiceKeyPanelView(
    context: Context,
    private val host: VoicePanelHost
) : LinearLayout(context) {

    private val mainHandler = Handler(Looper.getMainLooper())
    private val recorder = PcmAudioRecorder(context)
    private val prefs = context.getSharedPreferences("voicekey_ime_ux", Context.MODE_PRIVATE)

    private val profileBar: LinearLayout
    private val candidateBar: LinearLayout
    private val candidateScroll: HorizontalScrollView
    private val statusView: TextView
    private val levelBar: ProgressBar
    private val micButton: Button
    private val modeToggleBtn: Button
    private val autoReturnBtn: Button

    @Volatile
    private var activeSessionHandle: Long = 0L
    @Volatile
    private var isRecording: Boolean = false
    @Volatile
    private var slideCancelArmed: Boolean = false
    private var touchStartY: Float = 0f

    private var lastCommittedLength: Int = 0
    private var tapToTalkMode: Boolean = prefs.getBoolean("tap_to_talk", false)
    private var autoReturnAfterCommit: Boolean = prefs.getBoolean("auto_return", false)

    private val dark = (resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES
    private val bgSurface = if (dark) Color.parseColor("#11151C") else Color.parseColor("#F1F5F9")
    private val bgCard = if (dark) Color.parseColor("#1E2430") else Color.parseColor("#FFFFFF")
    private val strokeSubtle = if (dark) Color.parseColor("#2D3648") else Color.parseColor("#CBD5E1")
    private val fgPrimary = if (dark) Color.parseColor("#F8FAFC") else Color.parseColor("#0F172A")
    private val fgMuted = if (dark) Color.parseColor("#94A3B8") else Color.parseColor("#475569")
    private val accentBlue = Color.parseColor("#2563EB")
    private val accentTeal = Color.parseColor("#0F766E")
    private val accentRed = Color.parseColor("#DC2626")
    private val accentDarkRed = Color.parseColor("#991B1B")
    private val accentAmber = Color.parseColor("#D97706")

    private fun dp(v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP,
        v.toFloat(),
        resources.displayMetrics
    ).toInt()

    private fun pill(bg: Int, radiusDp: Int = 14, stroke: Int = Color.TRANSPARENT): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(radiusDp).toFloat()
            setColor(bg)
            if (stroke != Color.TRANSPARENT) {
                setStroke(dp(1), stroke)
            }
        }
    }

    init {
        orientation = VERTICAL
        setBackgroundColor(bgSurface)
        setPadding(dp(12), dp(10), dp(12), dp(12))

        // Row 1: Full-width horizontal Profile quick-switch pill bar (uncluttered)
        profileBar = LinearLayout(context).apply {
            orientation = HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val profileScroll = HorizontalScrollView(context).apply {
            isHorizontalScrollBarEnabled = false
            addView(profileBar)
        }
        addView(profileScroll, LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(8)
        })

        // Row 2A: Dual-channel candidate swap strip (shown when multi-channel results arrive)
        candidateBar = LinearLayout(context).apply {
            orientation = HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        candidateScroll = HorizontalScrollView(context).apply {
            isHorizontalScrollBarEnabled = false
            visibility = View.GONE
            addView(candidateBar)
        }
        addView(candidateScroll, LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(6)
        })

        // Row 2B: Live status + audio level bar
        val statusCard = LinearLayout(context).apply {
            orientation = VERTICAL
            background = pill(bgCard, 12, strokeSubtle)
            setPadding(dp(10), dp(7), dp(10), dp(7))
        }
        statusView = TextView(context).apply {
            text = "就绪 · 豆包+千问双路并发 · 本地 McAdams 脱敏"
            setTextColor(fgMuted)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            maxLines = 2
            ellipsize = TextUtils.TruncateAt.START
        }
        levelBar = ProgressBar(context, null, android.R.attr.progressBarStyleHorizontal).apply {
            max = 100
            progress = 0
            visibility = View.GONE
        }
        statusCard.addView(statusView)
        statusCard.addView(levelBar, LayoutParams(LayoutParams.MATCH_PARENT, dp(4)).apply { topMargin = dp(4) })
        addView(statusCard, LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(8)
        })

        // Row 3: Quick punctuation & micro-edit strip
        val punctRow = LinearLayout(context).apply {
            orientation = HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        val quickItems: List<Pair<String, () -> Unit>> = listOf(
            "，" to { commitQuick("，") },
            "。" to { commitQuick("。") },
            "？" to { commitQuick("？") },
            "换行" to { commitQuick("\n") },
            "撤回上句" to { undoLastUtterance() },
            "⌫" to { host.onDeleteBackward(1) }
        )
        for ((idx, pair) in quickItems.withIndex()) {
            val (label, action) = pair
            val weight = if (label == "撤回上句") 1.65f else 1f
            val b = makeChip(label, bgCard, fgPrimary, strokeSubtle, action)
            punctRow.addView(b, LayoutParams(0, dp(36), weight).apply {
                if (idx < quickItems.lastIndex) marginEnd = dp(5)
            })
        }
        addView(punctRow, LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(10)
        })

        // Row 4: Primary one-thumb action zone
        val mainRow = LinearLayout(context).apply {
            orientation = HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }

        val switchBackBtn = Button(context).apply {
            text = "⌨ 键盘"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            typeface = Typeface.DEFAULT_BOLD
            setTextColor(fgPrimary)
            background = pill(bgCard, 18, strokeSubtle)
            isAllCaps = false
            setPadding(0, 0, 0, 0)
            setOnClickListener { host.onSwitchBackKeyboard() }
        }

        micButton = Button(context).apply {
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 15.5f)
            typeface = Typeface.DEFAULT_BOLD
            setTextColor(Color.WHITE)
            background = pill(accentBlue, 22)
            isAllCaps = false
            setOnTouchListener { _, ev -> handleMicTouch(ev) }
        }
        updateIdleMicLabel()

        val sendBtn = Button(context).apply {
            text = "发送 ↵"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            typeface = Typeface.DEFAULT_BOLD
            setTextColor(Color.WHITE)
            background = pill(accentTeal, 18)
            isAllCaps = false
            setPadding(0, 0, 0, 0)
            setOnClickListener { host.onSendAction() }
        }

        mainRow.addView(switchBackBtn, LayoutParams(dp(72), dp(58)).apply { marginEnd = dp(8) })
        mainRow.addView(micButton, LayoutParams(0, dp(58), 1f).apply { marginEnd = dp(8) })
        mainRow.addView(sendBtn, LayoutParams(dp(72), dp(58)))
        addView(mainRow, LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(8)
        })

        // Row 5: Unobtrusive UX footer toggles & privacy indicator
        val footer = LinearLayout(context).apply {
            orientation = HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }
        modeToggleBtn = makeFooterPill(if (tapToTalkMode) "模式: 点按" else "模式: 按住") {
            tapToTalkMode = !tapToTalkMode
            prefs.edit().putBoolean("tap_to_talk", tapToTalkMode).apply()
            modeToggleBtn.text = if (tapToTalkMode) "模式: 点按" else "模式: 按住"
            updateIdleMicLabel()
        }
        autoReturnBtn = makeFooterPill(if (autoReturnAfterCommit) "说完切回: 开" else "说完切回: 关") {
            autoReturnAfterCommit = !autoReturnAfterCommit
            prefs.edit().putBoolean("auto_return", autoReturnAfterCommit).apply()
            autoReturnBtn.text = if (autoReturnAfterCommit) "说完切回: 开" else "说完切回: 关"
        }
        val privacyTag = TextView(context).apply {
            text = "🛡 NEON Opus · 0 无障碍"
            setTextColor(fgMuted)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 10.5f)
            gravity = Gravity.END
        }
        footer.addView(modeToggleBtn, LayoutParams(LayoutParams.WRAP_CONTENT, dp(26)).apply { marginEnd = dp(6) })
        footer.addView(autoReturnBtn, LayoutParams(LayoutParams.WRAP_CONTENT, dp(26)).apply { marginEnd = dp(6) })
        footer.addView(privacyTag, LayoutParams(0, LayoutParams.WRAP_CONTENT, 1f))
        addView(footer)

        refreshProfiles()
    }

    private fun handleMicTouch(ev: MotionEvent): Boolean {
        if (tapToTalkMode) {
            if (ev.action == MotionEvent.ACTION_UP) {
                if (isRecording) stopDictation() else startDictation()
            }
            return true
        }
        return when (ev.action) {
            MotionEvent.ACTION_DOWN -> {
                touchStartY = ev.y
                slideCancelArmed = false
                startDictation()
                true
            }
            MotionEvent.ACTION_MOVE -> {
                if (isRecording) {
                    val deltaY = touchStartY - ev.y
                    val shouldCancel = deltaY > dp(50)
                    if (shouldCancel != slideCancelArmed) {
                        slideCancelArmed = shouldCancel
                        vibrateTick(12L)
                        if (shouldCancel) {
                            micButton.text = "松手取消本次语音"
                            micButton.background = pill(accentDarkRed, 22)
                        } else {
                            micButton.text = "正在听 · 上滑取消"
                            micButton.background = pill(accentRed, 22)
                        }
                    }
                }
                true
            }
            MotionEvent.ACTION_UP -> {
                if (slideCancelArmed) cancelDictation() else stopDictation()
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

    fun refreshProfiles() {
        val profiles = runCatching { VoiceKeyRuntime.listProfiles(context) }.getOrDefault(emptyList())
        profileBar.removeAllViews()
        for (p in profiles) {
            val shortName = p.name.substringBefore(" (").trim().ifBlank { p.id }
            val chip = Button(context).apply {
                text = if (p.active) "● $shortName" else shortName
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                typeface = if (p.active) Typeface.DEFAULT_BOLD else Typeface.DEFAULT
                isAllCaps = false
                minWidth = 0
                minimumWidth = 0
                setPadding(dp(12), 0, dp(12), 0)
                setTextColor(if (p.active) Color.WHITE else fgMuted)
                background = if (p.active) pill(accentTeal, 16) else pill(bgCard, 16, strokeSubtle)
                setOnClickListener {
                    VoiceKeyRuntime.setActiveProfile(context, p.id)
                    VoiceKeyRuntime.prewarm(context, p.id)
                    statusView.text = "已切至：${p.name}"
                    refreshProfiles()
                    host.onProfileChanged(p.id, p.name)
                }
            }
            profileBar.addView(chip, LayoutParams(LayoutParams.WRAP_CONTENT, dp(34)).apply { marginEnd = dp(6) })
        }
    }

    fun showCandidates(cands: List<CandidateItem>) {
        candidateBar.removeAllViews()
        var shown = 0
        for (c in cands) {
            if (c.text.isBlank()) continue
            shown++
            val label = "${c.providerId} ${c.latencyMs}ms · ${c.text.take(16)}"
            val chip = Button(context).apply {
                text = if (c.selected) "✓ $label" else label
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
                isAllCaps = false
                minWidth = 0
                minimumWidth = 0
                setPadding(dp(10), 0, dp(10), 0)
                setTextColor(Color.WHITE)
                background = pill(if (c.selected) accentBlue else Color.parseColor("#334155"), 12)
                setOnClickListener { replaceLastUtterance(c.text) }
            }
            candidateBar.addView(chip, LayoutParams(LayoutParams.WRAP_CONTENT, dp(30)).apply { marginEnd = dp(6) })
        }
        candidateScroll.visibility = if (shown > 0) View.VISIBLE else View.GONE
    }

    private fun updateIdleMicLabel() {
        micButton.text = if (tapToTalkMode) "🎙 点按开始说话" else "🎙 按住说话 · 上滑取消"
        micButton.background = pill(accentBlue, 22)
    }

    private fun startDictation() {
        if (activeSessionHandle > 0L) return
        isRecording = true
        micButton.text = if (tapToTalkMode) "正在听 · 点击结束" else "正在听 · 上滑取消"
        micButton.background = pill(accentRed, 22)
        levelBar.visibility = View.VISIBLE
        levelBar.progress = 10
        statusView.text = "麦克风预热中..."

        val sh = VoiceKeyRuntime.startSession(
            context = context,
            profileId = "",
            sessionId = "vk-${System.currentTimeMillis()}",
            listener = object : SessionListener {
                override fun onPartial(providerId: String, text: String) {
                    mainHandler.post {
                        statusView.text = "[$providerId] $text"
                        host.onComposingText(text)
                    }
                }

                override fun onCandidates(snapshot: CandidateSnapshot) {
                    if (snapshot.final) {
                        mainHandler.post { showCandidates(snapshot.candidates) }
                    }
                }

                override fun onFinal(providerId: String, text: String, latencyMs: Long) {
                    mainHandler.post {
                        activeSessionHandle = 0L
                        isRecording = false
                        levelBar.visibility = View.GONE
                        updateIdleMicLabel()
                        if (text.isNotEmpty()) {
                            host.onCommitText(text)
                            lastCommittedLength = text.length
                            statusView.text = "✓ [$providerId ${latencyMs}ms] $text"
                            vibrateTick(14L)
                            if (autoReturnAfterCommit) {
                                mainHandler.postDelayed({ host.onSwitchBackKeyboard() }, 180L)
                            }
                        } else {
                            host.onFinishComposing()
                            statusView.text = "未检测到语音"
                        }
                    }
                }

                override fun onError(providerId: String, message: String) {
                    mainHandler.post {
                        activeSessionHandle = 0L
                        isRecording = false
                        levelBar.visibility = View.GONE
                        updateIdleMicLabel()
                        host.onFinishComposing()
                        statusView.text = "失败 ($providerId): $message"
                    }
                }
            }
        )
        if (sh <= 0L) {
            isRecording = false
            levelBar.visibility = View.GONE
            updateIdleMicLabel()
            statusView.text = "启动识别会话失败"
            return
        }
        activeSessionHandle = sh

        val started = recorder.start(
            onReady = { mainHandler.post { statusView.text = "正在录音 · 实时流式识别中..." } },
            onPcm = { bytes, len, amp ->
                VoiceKeyRuntime.pushPcm16(sh, bytes, 0, len)
                val pct = (amp * 100f).toInt().coerceIn(8, 100)
                mainHandler.post { levelBar.progress = pct }
            },
            onError = { err ->
                mainHandler.post {
                    statusView.text = err
                    cancelDictation()
                }
            }
        )
        if (!started) cancelDictation()
    }

    private fun stopDictation() {
        val sh = activeSessionHandle
        isRecording = false
        recorder.stop()
        if (sh > 0L) {
            micButton.text = "定稿中..."
            micButton.background = pill(accentAmber, 22)
            Thread { VoiceKeyRuntime.finishSession(sh) }.start()
        }
    }

    fun injectWavFileForTest(wavPath: String) {
        if (activeSessionHandle > 0L) return
        val file = java.io.File(wavPath)
        if (!file.exists()) {
            statusView.text = "测试 WAV 不存在: $wavPath"
            return
        }
        isRecording = true
        micButton.text = "正在听 · 实机音频流测试"
        micButton.background = pill(accentRed, 22)
        levelBar.visibility = View.VISIBLE
        levelBar.progress = 45
        statusView.text = "正在流式识别..."

        val sh = VoiceKeyRuntime.startSession(
            context = context,
            profileId = "",
            sessionId = "ime-wav-${System.currentTimeMillis()}",
            listener = object : SessionListener {
                override fun onPartial(providerId: String, text: String) {
                    mainHandler.post {
                        statusView.text = "[$providerId] $text"
                        host.onComposingText(text)
                    }
                }

                override fun onCandidates(snapshot: CandidateSnapshot) {
                    if (snapshot.final) {
                        mainHandler.post { showCandidates(snapshot.candidates) }
                    }
                }

                override fun onFinal(providerId: String, text: String, latencyMs: Long) {
                    mainHandler.post {
                        activeSessionHandle = 0L
                        isRecording = false
                        levelBar.visibility = View.GONE
                        updateIdleMicLabel()
                        if (text.isNotEmpty()) {
                            host.onCommitText(text)
                            lastCommittedLength = text.length
                            statusView.text = "✓ [$providerId ${latencyMs}ms] $text"
                            vibrateTick(14L)
                            if (autoReturnAfterCommit) {
                                mainHandler.postDelayed({ host.onSwitchBackKeyboard() }, 180L)
                            }
                        } else {
                            host.onFinishComposing()
                            statusView.text = "未检测到语音"
                        }
                    }
                }

                override fun onError(providerId: String, message: String) {
                    mainHandler.post {
                        activeSessionHandle = 0L
                        isRecording = false
                        levelBar.visibility = View.GONE
                        updateIdleMicLabel()
                        host.onFinishComposing()
                        statusView.text = "失败 ($providerId): $message"
                    }
                }
            }
        )
        if (sh <= 0L) {
            isRecording = false
            levelBar.visibility = View.GONE
            updateIdleMicLabel()
            return
        }
        activeSessionHandle = sh

        Thread({
            try {
                val raw = file.readBytes()
                var pos = 12
                var pcm: ByteArray? = null
                while (pos + 8 <= raw.size) {
                    val id = String(raw, pos, 4)
                    val len = (raw[pos + 4].toInt() and 0xFF) or
                        ((raw[pos + 5].toInt() and 0xFF) shl 8) or
                        ((raw[pos + 6].toInt() and 0xFF) shl 16) or
                        ((raw[pos + 7].toInt() and 0xFF) shl 24)
                    pos += 8
                    if (id == "data") {
                        pcm = raw.copyOfRange(pos, minOf(pos + len, raw.size))
                        break
                    }
                    pos += len + (len % 2)
                }
                val audio = pcm ?: ByteArray(0)
                var off = 0
                while (off < audio.size && isRecording) {
                    val n = minOf(1280, audio.size - off)
                    VoiceKeyRuntime.pushPcm16(sh, audio, off, n)
                    off += n
                    Thread.sleep(15L)
                }
                VoiceKeyRuntime.finishSession(sh)
            } catch (t: Throwable) {
                mainHandler.post {
                    statusView.text = "测试流异常: ${t.message}"
                    cancelDictation()
                }
            }
        }, "vk-ime-wav-test").start()
    }

    fun cancelDictation() {
        isRecording = false
        recorder.stop()
        val sh = activeSessionHandle
        activeSessionHandle = 0L
        if (sh > 0L) VoiceKeyRuntime.cancelSession(sh)
        host.onComposingText("")
        levelBar.visibility = View.GONE
        statusView.text = "已取消"
        updateIdleMicLabel()
    }

    private fun commitQuick(s: String) {
        host.onCommitText(s)
        lastCommittedLength = s.length
    }

    private fun undoLastUtterance() {
        if (lastCommittedLength > 0) {
            host.onDeleteBackward(lastCommittedLength)
            lastCommittedLength = 0
            statusView.text = "已撤回上一句"
        }
    }

    fun replaceLastUtterance(newText: String) {
        if (lastCommittedLength > 0) {
            host.onDeleteBackward(lastCommittedLength)
        }
        host.onCommitText(newText)
        lastCommittedLength = newText.length
        statusView.text = "已原位替换为：$newText"
    }

    private fun makeChip(label: String, bg: Int, fg: Int, stroke: Int, onClick: () -> Unit): Button {
        return Button(context).apply {
            text = label
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            setTextColor(fg)
            background = pill(bg, 10, stroke)
            isAllCaps = false
            minWidth = 0
            minimumWidth = 0
            setPadding(dp(4), 0, dp(4), 0)
            setOnClickListener { onClick() }
        }
    }

    private fun makeFooterPill(label: String, onClick: () -> Unit): Button {
        return Button(context).apply {
            text = label
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 10.5f)
            setTextColor(fgMuted)
            background = pill(bgCard, 10, strokeSubtle)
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
                context.getSystemService(VibratorManager::class.java)?.defaultVibrator
            } else {
                @Suppress("DEPRECATION")
                context.getSystemService(Vibrator::class.java)
            }
            vib?.vibrate(VibrationEffect.createOneShot(abs(ms), VibrationEffect.DEFAULT_AMPLITUDE))
        }
    }
}
