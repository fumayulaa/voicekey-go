package com.voicekey.android.ime

import android.inputmethodservice.InputMethodService
import android.view.KeyEvent
import android.view.View
import android.view.inputmethod.EditorInfo
import com.voicekey.android.core.VoiceKeyRuntime

/**
 * Mode 2: Thin zero-accessibility Voice-Only InputMethodService hosting the shared
 * ergonomic VoiceKeyPanelView.
 */
class VoiceKeyImeService : InputMethodService(), VoicePanelHost {
    private var panel: VoiceKeyPanelView? = null

    override fun onCreate() {
        super.onCreate()
        VoiceKeyRuntime.ensureInitialized(this)
        VoiceKeyRuntime.prewarm(this)
    }

    override fun onCreateInputView(): View {
        val v = VoiceKeyPanelView(this, this)
        panel = v
        return v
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
        panel?.cancelDictation()
        super.onDestroy()
    }
}
