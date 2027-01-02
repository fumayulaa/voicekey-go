package com.voicekey.android.ui

import android.Manifest
import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.Configuration
import android.graphics.Color
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Bundle
import android.provider.Settings
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.WindowInsets
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import com.voicekey.android.core.CandidateItem
import com.voicekey.android.core.ProfileSummary
import com.voicekey.android.core.VoiceKeyRuntime
import com.voicekey.android.ime.VoiceKeyPanelView
import com.voicekey.android.ime.VoicePanelHost

/**
 * Edge-to-edge-safe, card-based Multi-Profile VoiceKey Center with:
 *  - Clean status hero & privacy badges (0 Accessibility / ARM64 NEON / 16KB)
 *  - Structured Profile cards displaying plugin-in-plugin pipeline topology
 *  - Interactive docked VoiceKeyPanelView (100% shared with VoiceKeyImeService)
 *  - Collapsible Advanced JSON Editor drawer (collapsed by default)
 */
class MainActivity : Activity() {
    private lateinit var statusBanner: TextView
    private lateinit var scratchInput: EditText
    private lateinit var profileCardsBox: LinearLayout
    private lateinit var jsonDrawer: LinearLayout
    private lateinit var jsonToggleBtn: Button
    private lateinit var jsonEditor: EditText
    private lateinit var panelDock: LinearLayout
    private lateinit var panelToggleBtn: Button
    private var livePanel: VoiceKeyPanelView? = null
    private var jsonExpanded = false
    private var panelExpanded = false

    private val dark: Boolean
        get() = (resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES

    private fun dp(v: Int): Int = TypedValue.applyDimension(
        TypedValue.COMPLEX_UNIT_DIP,
        v.toFloat(),
        resources.displayMetrics
    ).toInt()

    private fun cardBg(bg: Int, radiusDp: Int = 16, strokeColor: Int = Color.TRANSPARENT, strokeDp: Int = 1): GradientDrawable {
        return GradientDrawable().apply {
            shape = GradientDrawable.RECTANGLE
            cornerRadius = dp(radiusDp).toFloat()
            setColor(bg)
            if (strokeColor != Color.TRANSPARENT) {
                setStroke(dp(strokeDp), strokeColor)
            }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        requestWindowFeature(android.view.Window.FEATURE_NO_TITLE)
        actionBar?.hide()
        VoiceKeyRuntime.ensureInitialized(this)
        val bridgeAddr = VoiceKeyRuntime.ensureLocalBridgeStarted(this)
        val bridgeToken = VoiceKeyRuntime.getOrCreateBridgeToken(this)
        runCatching { startService(Intent(this, com.voicekey.android.plugin.LocalBridgeService::class.java)) }

        if (checkSelfPermission(Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(arrayOf(Manifest.permission.RECORD_AUDIO), 1001)
        }

        val bgPage = if (dark) Color.parseColor("#0B0F17") else Color.parseColor("#F8FAFC")
        val bgCard = if (dark) Color.parseColor("#141B26") else Color.parseColor("#FFFFFF")
        val bgInput = if (dark) Color.parseColor("#1C2433") else Color.parseColor("#F1F5F9")
        val border = if (dark) Color.parseColor("#243044") else Color.parseColor("#E2E8F0")
        val fgTitle = if (dark) Color.parseColor("#F8FAFC") else Color.parseColor("#0F172A")
        val fgSub = if (dark) Color.parseColor("#94A3B8") else Color.parseColor("#475569")
        val teal = Color.parseColor("#0F766E")
        val blue = Color.parseColor("#2563EB")

        val outer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(bgPage)
        }

        val content = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(16), dp(16), dp(16), dp(16))
        }

        // 1. Hero Header Card (edge-to-edge safe)
        val heroCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = cardBg(bgCard, 18, border)
            setPadding(dp(16), dp(14), dp(16), dp(14))
        }
        heroCard.addView(TextView(this).apply {
            text = "VoiceKey"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 22f)
            typeface = Typeface.DEFAULT_BOLD
            setTextColor(fgTitle)
        })
        heroCard.addView(TextView(this).apply {
            text = "插件套插件 · 多配置隐私语音引擎"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            setTextColor(fgSub)
            setPadding(0, dp(2), 0, dp(10))
        })

        // 2x2 responsive badge grid so all 4 labels fit cleanly at 560dpi without horizontal clipping
        val badgeLabels = listOf("ARM64 NEON Opus", "0 无障碍", "16KB 页对齐", "长按空格内嵌")
        val badgeGrid = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        for (rowIdx in 0 until 2) {
            val row = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            for (colIdx in 0 until 2) {
                val b = badgeLabels[rowIdx * 2 + colIdx]
                row.addView(TextView(this).apply {
                    text = b
                    isSingleLine = true
                    gravity = Gravity.CENTER
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 11f)
                    setTextColor(if (b == "0 无障碍") teal else fgSub)
                    background = cardBg(bgInput, 10, border)
                    setPadding(dp(8), dp(5), dp(8), dp(5))
                }, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
                    if (colIdx == 0) marginEnd = dp(6)
                })
            }
            badgeGrid.addView(row, LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply {
                if (rowIdx == 0) bottomMargin = dp(6)
            })
        }
        heroCard.addView(badgeGrid)

        statusBanner = TextView(this).apply {
            text = "✓ 核心引擎就绪 · 按住小企鹅空格直接语音，松手即出字"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            setTextColor(teal)
            setPadding(0, dp(10), 0, 0)
        }
        heroCard.addView(statusBanner)
        content.addView(heroCard, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(12)
        })

        // 2. Quick Sandbox Card (Test input + IME settings + Toggle live panel preview)
        val sandboxCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = cardBg(bgCard, 16, border)
            setPadding(dp(14), dp(12), dp(14), dp(12))
        }
        scratchInput = EditText(this).apply {
            hint = "语音试验区：下方直接试按语音面板或点此调起小企鹅..."
            setHintTextColor(fgSub)
            setTextColor(fgTitle)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 14f)
            background = cardBg(bgInput, 12, border)
            setPadding(dp(12), dp(10), dp(12), dp(10))
            minLines = 2
            gravity = Gravity.TOP or Gravity.START
        }
        sandboxCard.addView(scratchInput, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(10)
        })

        val actionRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        panelToggleBtn = Button(this).apply {
            text = "展开语音面板预览 ▸"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            typeface = Typeface.DEFAULT_BOLD
            setTextColor(Color.WHITE)
            background = cardBg(blue, 12)
            isAllCaps = false
            setOnClickListener { togglePanelPreview() }
        }
        val imeSettingsBtn = Button(this).apply {
            text = "系统输入法设置"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            setTextColor(fgTitle)
            background = cardBg(bgInput, 12, border)
            isAllCaps = false
            setOnClickListener { startActivity(Intent(Settings.ACTION_INPUT_METHOD_SETTINGS)) }
        }
        actionRow.addView(panelToggleBtn, LinearLayout.LayoutParams(0, dp(40), 1.2f).apply { marginEnd = dp(8) })
        actionRow.addView(imeSettingsBtn, LinearLayout.LayoutParams(0, dp(40), 1f))
        sandboxCard.addView(actionRow)
        content.addView(sandboxCard, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(14)
        })

        // 2.5. Local Xime Plugin Loopback Bridge Card (127.0.0.1 + Token, 0 WakeLock)
        val bridgeCard = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            background = cardBg(bgCard, 16, border)
            setPadding(dp(14), dp(12), dp(14), dp(12))
        }
        val maskedToken = if (bridgeToken.length >= 12) {
            "${bridgeToken.take(6)}••••••${bridgeToken.takeLast(4)}"
        } else {
            "••••••"
        }
        bridgeCard.addView(TextView(this).apply {
            text = "Xime 插件本机回环桥接 · ${if (bridgeAddr.isNotEmpty()) "已监听 $bridgeAddr" else "未启动"}"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            typeface = Typeface.DEFAULT_BOLD
            setTextColor(fgTitle)
        })
        bridgeCard.addView(TextView(this).apply {
            text = "仅 127.0.0.1 · 强制 Token ($maskedToken) · 0 WakeLock · 0 轮询"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11.5f)
            setTextColor(fgSub)
            setPadding(0, dp(3), 0, dp(8))
        })
        val copyTokBtn = Button(this).apply {
            text = "复制本机回环 Token（粘贴到 Xime 插件设置）"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            setTextColor(fgTitle)
            background = cardBg(bgInput, 10, border)
            isAllCaps = false
            setOnClickListener {
                val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
                cm?.setPrimaryClip(ClipData.newPlainText("VoiceKey Bridge Token", bridgeToken))
                statusBanner.text = "✓ 已复制本机回环 Token（仅本机 127.0.0.1 有效）"
            }
        }
        bridgeCard.addView(copyTokBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, dp(38)))
        content.addView(bridgeCard, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(14)
        })

        // 3. Multi-Profile Structured Cards
        content.addView(TextView(this).apply {
            text = "语音配置方案（Profiles · 点击立即热切换）"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13.5f)
            typeface = Typeface.DEFAULT_BOLD
            setTextColor(fgTitle)
            setPadding(dp(2), 0, 0, dp(8))
        })
        profileCardsBox = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        content.addView(profileCardsBox)

        // 4. Collapsible Advanced Plugin-Tree JSON Drawer (collapsed by default!)
        jsonToggleBtn = Button(this).apply {
            text = "展开高级多配置插件树 JSON 编辑器 ▸"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            setTextColor(fgSub)
            background = cardBg(bgCard, 14, border)
            isAllCaps = false
            gravity = Gravity.START or Gravity.CENTER_VERTICAL
            setPadding(dp(14), 0, dp(14), 0)
            setOnClickListener { toggleJsonDrawer() }
        }
        content.addView(jsonToggleBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, dp(44)).apply {
            topMargin = dp(6)
        })

        jsonDrawer = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            background = cardBg(bgCard, 14, border)
            setPadding(dp(12), dp(12), dp(12), dp(12))
        }
        val jsonActions = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
        val applyBtn = Button(this).apply {
            text = "校验并热更新 JSON"
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12.5f)
            typeface = Typeface.DEFAULT_BOLD
            setTextColor(Color.WHITE)
            background = cardBg(teal, 10)
            isAllCaps = false
            setOnClickListener {
                val err = VoiceKeyRuntime.applyBundleJson(this@MainActivity, jsonEditor.text.toString())
                if (err == null) {
                    statusBanner.text = "✓ 配置校验通过并已热更新"
                    refreshProfileCards()
                    livePanel?.refreshProfiles()
                } else {
                    statusBanner.text = "✗ 配置校验失败：$err"
                }
            }
        }
        jsonActions.addView(applyBtn, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, dp(40)))
        jsonDrawer.addView(jsonActions, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            bottomMargin = dp(8)
        })
        jsonEditor = EditText(this).apply {
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 11f)
            typeface = Typeface.MONOSPACE
            setTextColor(fgTitle)
            background = cardBg(bgInput, 10, border)
            setPadding(dp(10), dp(10), dp(10), dp(10))
            minLines = 10
            setText(VoiceKeyRuntime.getBundleJson(this@MainActivity))
        }
        jsonDrawer.addView(jsonEditor)
        content.addView(jsonDrawer, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
            topMargin = dp(8)
        })

        val scroll = ScrollView(this).apply { addView(content) }
        outer.addView(scroll, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f))

        // 5. Docked live VoiceKeyPanelView (100% identical widget to VoiceKeyImeService)
        panelDock = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            visibility = View.GONE
            setBackgroundColor(border)
            setPadding(0, dp(1), 0, 0)
        }
        val panel = VoiceKeyPanelView(this, object : VoicePanelHost {
            override fun onComposingText(text: String) {
                statusBanner.text = if (text.isBlank()) "已取消" else "实时流式：$text"
            }
            override fun onCommitText(text: String) {
                val cur = scratchInput.text?.toString().orEmpty()
                scratchInput.setText(cur + text)
                scratchInput.setSelection(scratchInput.text.length)
            }
            override fun onFinishComposing() {}
            override fun onDeleteBackward(count: Int) {
                val cur = scratchInput.text?.toString().orEmpty()
                if (cur.isNotEmpty() && count > 0) {
                    val keep = (cur.length - count).coerceAtLeast(0)
                    scratchInput.setText(cur.substring(0, keep))
                    scratchInput.setSelection(keep)
                }
            }
            override fun onSendAction() {
                statusBanner.text = "✓ 已触发发送：${scratchInput.text}"
            }
            override fun onSwitchBackKeyboard() {
                togglePanelPreview()
            }
            override fun onProfileChanged(profileId: String, profileName: String) {
                statusBanner.text = "✓ 已切换配置：$profileName"
                jsonEditor.setText(VoiceKeyRuntime.getBundleJson(this@MainActivity))
                refreshProfileCards()
            }
        })
        // Populate realistic candidate pills in preview so user can inspect & tap-test dual-channel swap
        panel.showCandidates(
            listOf(
                CandidateItem("doubao", "豆包", "你好。", 1569, "", true),
                CandidateItem("qwen", "千问", "你好", 1546, "", false)
            )
        )
        livePanel = panel
        panelDock.addView(panel)
        outer.addView(panelDock, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT))

        // Respect Android 16 edge-to-edge system bars cleanly
        outer.setOnApplyWindowInsetsListener { v, insets ->
            val sys = insets.getInsets(WindowInsets.Type.systemBars())
            v.setPadding(sys.left, sys.top, sys.right, sys.bottom)
            insets
        }

        refreshProfileCards()
        setContentView(outer)

        // Match status & navigation bar icon contrast cleanly in light/dark mode (Android 16)
        if (android.os.Build.VERSION.SDK_INT >= android.os.Build.VERSION_CODES.R) {
            window.insetsController?.let { ctrl ->
                val lightFlags = android.view.WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS or
                    android.view.WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS
                ctrl.setSystemBarsAppearance(if (dark) 0 else lightFlags, lightFlags)
            }
        }
    }

    private fun togglePanelPreview() {
        panelExpanded = !panelExpanded
        panelDock.visibility = if (panelExpanded) View.VISIBLE else View.GONE
        panelToggleBtn.text = if (panelExpanded) "收起语音面板预览 ▾" else "展开语音面板预览 ▸"
    }

    private fun toggleJsonDrawer() {
        jsonExpanded = !jsonExpanded
        jsonDrawer.visibility = if (jsonExpanded) View.VISIBLE else View.GONE
        jsonToggleBtn.text = if (jsonExpanded) "收起高级多配置插件树 JSON ▾" else "展开高级多配置插件树 JSON 编辑器 ▸"
    }

    private fun pipelineBadgesFor(p: ProfileSummary): List<String> = when (p.id) {
        "privacy_dual" -> listOf("McAdams 标准", "豆包+千问双路", "微信灾备", "热词纠偏")
        "fast_qwen" -> listOf("McAdams 标准", "千问单路极速", "豆包灾备", "594ms 首字")
        "high_privacy_strong" -> listOf("McAdams 强档", "豆包+千问双路", "高隐私")
        "polish_dual" -> listOf("profile_ref 嵌套", "双路主力", "中英空格/润色")
        else -> p.tags.ifEmpty { listOf("自定义插件树") }
    }

    private fun refreshProfileCards() {
        val bgCard = if (dark) Color.parseColor("#141B26") else Color.parseColor("#FFFFFF")
        val bgActive = if (dark) Color.parseColor("#102528") else Color.parseColor("#F0FDFA")
        val bgChip = if (dark) Color.parseColor("#1E293B") else Color.parseColor("#F1F5F9")
        val border = if (dark) Color.parseColor("#243044") else Color.parseColor("#E2E8F0")
        val teal = Color.parseColor("#0F766E")
        val fgTitle = if (dark) Color.parseColor("#F8FAFC") else Color.parseColor("#0F172A")
        val fgSub = if (dark) Color.parseColor("#94A3B8") else Color.parseColor("#475569")

        profileCardsBox.removeAllViews()
        for (p in VoiceKeyRuntime.listProfiles(this)) {
            val card = LinearLayout(this).apply {
                orientation = LinearLayout.VERTICAL
                background = cardBg(
                    bg = if (p.active) bgActive else bgCard,
                    radiusDp = 16,
                    strokeColor = if (p.active) teal else border,
                    strokeDp = if (p.active) 2 else 1
                )
                setPadding(dp(14), dp(12), dp(14), dp(12))
                setOnClickListener {
                    VoiceKeyRuntime.setActiveProfile(this@MainActivity, p.id)
                    VoiceKeyRuntime.prewarm(this@MainActivity, p.id)
                    statusBanner.text = "✓ 已启用配置：${p.name}"
                    jsonEditor.setText(VoiceKeyRuntime.getBundleJson(this@MainActivity))
                    refreshProfileCards()
                    livePanel?.refreshProfiles()
                }
            }

            val topLine = LinearLayout(this).apply {
                orientation = LinearLayout.HORIZONTAL
                gravity = Gravity.CENTER_VERTICAL
            }
            topLine.addView(TextView(this).apply {
                text = p.name
                setTextSize(TypedValue.COMPLEX_UNIT_SP, 14.5f)
                typeface = Typeface.DEFAULT_BOLD
                setTextColor(fgTitle)
            }, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
            if (p.active) {
                topLine.addView(TextView(this).apply {
                    text = "● 当前启用"
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 11f)
                    typeface = Typeface.DEFAULT_BOLD
                    setTextColor(Color.WHITE)
                    background = cardBg(teal, 10)
                    setPadding(dp(8), dp(3), dp(8), dp(3))
                })
            }
            card.addView(topLine)

            if (p.description.isNotBlank()) {
                card.addView(TextView(this).apply {
                    text = p.description
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
                    setTextColor(fgSub)
                    setPadding(0, dp(4), 0, dp(8))
                })
            }

            val tagsRow = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL }
            for (tag in pipelineBadgesFor(p)) {
                tagsRow.addView(TextView(this).apply {
                    text = tag
                    isSingleLine = true
                    setTextSize(TypedValue.COMPLEX_UNIT_SP, 10.5f)
                    setTextColor(if (p.active) teal else fgSub)
                    background = cardBg(bgChip, 8)
                    setPadding(dp(7), dp(3), dp(7), dp(3))
                }, LinearLayout.LayoutParams(LinearLayout.LayoutParams.WRAP_CONTENT, LinearLayout.LayoutParams.WRAP_CONTENT).apply {
                    marginEnd = dp(5)
                })
            }
            card.addView(android.widget.HorizontalScrollView(this).apply {
                isHorizontalScrollBarEnabled = false
                addView(tagsRow)
            })

            profileCardsBox.addView(card, LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT
            ).apply { bottomMargin = dp(8) })
        }
    }

    override fun onDestroy() {
        livePanel?.cancelDictation()
        super.onDestroy()
    }
}
