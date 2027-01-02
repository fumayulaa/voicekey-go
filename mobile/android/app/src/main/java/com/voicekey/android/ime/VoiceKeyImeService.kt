package com.voicekey.android.ime

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.inputmethodservice.InputMethodService
import android.os.Build
import android.view.KeyEvent
import android.view.View
import android.view.WindowInsets
import android.view.inputmethod.EditorInfo
import android.widget.FrameLayout
import com.voicekey.android.BuildConfig
import com.voicekey.android.core.VoiceKeyRuntime

/**
 * Mode 2: Thin zero-accessibility Voice-Only InputMethodService hosting the shared
 * ergonomic VoiceKeyPanelView with Android 16 navigation-bar inset protection.
 */
class VoiceKeyImeService : InputMethodService(), VoicePanelHost {
    private var panel: VoiceKeyPanelView? = null

    private val testWavReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context?, intent: Intent?) {
            val wav = intent?.getStringExtra("wav")?.trim().orEmpty()
            if (wav.isNotEmpty()) {
                panel?.injectWavFileForTest(wav)
            }
        }
    }

    override fun onCreate() {
        super.onCreate()
        VoiceKeyRuntime.ensureInitialized(this)
        VoiceKeyRuntime.prewarm(this)
        if (BuildConfig.DEBUG) {
            val filter = IntentFilter("com.voicekey.android.ACTION_IME_TEST_WAV")
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                registerReceiver(testWavReceiver, filter, Context.RECEIVER_EXPORTED)
            } else {
                registerReceiver(testWavReceiver, filter)
            }
        }
    }

    override fun onCreateInputView(): View {
        val v = VoiceKeyPanelView(this, this)
        panel = v
        val dark = (resources.configuration.uiMode and android.content.res.Configuration.UI_MODE_NIGHT_MASK) ==
            android.content.res.Configuration.UI_MODE_NIGHT_YES
        val navBg = if (dark) android.graphics.Color.parseColor("#11151C") else android.graphics.Color.parseColor("#F1F5F9")
        window?.window?.let { win ->
            @Suppress("DEPRECATION")
            win.navigationBarColor = navBg
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                val flag = android.view.WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS
                win.insetsController?.setSystemBarsAppearance(if (dark) 0 else flag, flag)
            }
        }
        val wrapper = FrameLayout(this).apply {
            setBackgroundColor(navBg)
            addView(v)
            // Prevent ColorOS / Android 16 bottom gesture bar from overlapping Row 5 toggles.
            setOnApplyWindowInsetsListener { view, insets ->
                val nav = insets.getInsets(WindowInsets.Type.navigationBars())
                view.setPadding(nav.left, 0, nav.right, nav.bottom)
                insets
            }
        }
        return wrapper
    }

    override fun onStartInputView(info: EditorInfo?, restarting: Boolean) {
        super.onStartInputView(info, restarting)
        panel?.refreshProfiles()
        VoiceKeyRuntime.prewarm(this)
    }

    override fun onComposingText(text: String) {
        currentInputConnection?.setComposingText(text, 1)
    }

    override fun onCommitText(text: String) {
        currentInputConnection?.commitText(text, 1)
    }

    override fun onFinishComposing() {
        currentInputConnection?.finishComposingText()
    }

    override fun onDeleteBackward(count: Int) {
        if (count > 0) {
            currentInputConnection?.deleteSurroundingText(count, 0)
        }
    }

    override fun onSendAction() {
        val ic = currentInputConnection ?: return
        val action = currentInputEditorInfo?.imeOptions?.and(EditorInfo.IME_MASK_ACTION)
            ?: EditorInfo.IME_ACTION_NONE
        if (action != EditorInfo.IME_ACTION_NONE && action != EditorInfo.IME_ACTION_UNSPECIFIED) {
            ic.performEditorAction(action)
        } else {
            ic.sendKeyEvent(KeyEvent(KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_ENTER))
            ic.sendKeyEvent(KeyEvent(KeyEvent.ACTION_UP, KeyEvent.KEYCODE_ENTER))
        }
    }

    override fun onSwitchBackKeyboard() {
        if (!switchToPreviousInputMethod()) {
            switchToNextInputMethod(false)
        }
    }

    override fun onDestroy() {
        if (BuildConfig.DEBUG) {
            runCatching { unregisterReceiver(testWavReceiver) }
        }
        panel?.cancelDictation()
        super.onDestroy()
    }
}
