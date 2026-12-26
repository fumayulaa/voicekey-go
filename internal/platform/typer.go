package platform

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf16"
	"unicode/utf8"
)

// MaxUTF16Chunk is macOS CGEventKeyboardSetUnicodeString's safe chunk size (20 UTF-16 units).
const MaxUTF16Chunk = 20

// ErrTargetFocusChanged indicates that the active window, edit control, or cursor/selection
// changed (or user navigated cursor manually) when a streaming diff update was requested.
var ErrTargetFocusChanged = errors.New("platform/typer: target edit focus or caret changed; destructive backspace halted")

// VerifyInjectedInputCount validates that OS input synthesis (such as Win32 SendInput)
// injected every requested event, catching UIPI elevation blocks or zero/partial injection.
func VerifyInjectedInputCount(want, got int, sysErr error) error {
	if want <= 0 {
		return nil
	}
	if got != want {
		if sysErr != nil && sysErr.Error() != "The operation completed successfully." {
			return fmt.Errorf("platform: input injection blocked or incomplete (sent %d/%d: %w)", got, want, sysErr)
		}
		return fmt.Errorf("platform: input injection blocked or incomplete (sent %d/%d)", got, want)
	}
	return nil
}

// EvalWin32EditSelection determines whether an EM_GETSEL SendMessageTimeoutW response
// represents a genuine Win32 Edit/RichEdit caret selection (including empty Edit controls
// at offset 0 where selStart=0, selEnd=0, msgRes=0), while rejecting non-Edit windows
// (such as Chrome/Electron canvases) whose DefWindowProcW returns 0 for EM_GETSEL.
func EvalWin32EditSelection(sendOK bool, className string, selStart, selEnd uint32, msgRes uintptr) (caretStart, caretEnd int, hasCaret bool) {
	if !sendOK || selEnd < selStart {
		return 0, 0, false
	}
	cls := strings.ToLower(strings.TrimSpace(className))
	isEdit := strings.Contains(cls, "edit")
	if !isEdit {
		if selStart == 0 && selEnd == 0 {
			return 0, 0, false
		}
		if selEnd < 0xFFFF && (uint32(msgRes&0xFFFF) != selStart || uint32((msgRes>>16)&0xFFFF) != selEnd) {
			return 0, 0, false
		}
	}
	return int(selStart), int(selEnd), true
}

// AtomicReplacer is an optional Backend extension that emits backspaces and a
// UTF-8 suffix in a single OS input batch (e.g. one Win32 SendInput syscall).
type AtomicReplacer interface {
	ReplaceText(backspaces int, suffix string) error
}

// ComputeDiff calculates the minimal rune-level common-prefix edit transforming prev into next.
// It returns the number of Backspace presses required and the UTF-8 suffix to inject.
func ComputeDiff(prev, next string) (backspaces int, suffix string) {
	i, j := 0, 0
	for i < len(prev) && j < len(next) {
		pr, pw := utf8.DecodeRuneInString(prev[i:])
		nr, nw := utf8.DecodeRuneInString(next[j:])
		if pr != nr {
			break
		}
		i += pw
		j += nw
	}
	return utf8.RuneCountInString(prev[i:]), next[j:]
}

// SplitUTF16Chunks splits s into UTF-16 code-unit slices of at most maxUnits each,
// never splitting a surrogate pair across chunk boundaries.
func SplitUTF16Chunks(s string, maxUnits int) [][]uint16 {
	if s == "" {
		return nil
	}
	if maxUnits <= 0 {
		maxUnits = MaxUTF16Chunk
	}
	var chunks [][]uint16
	var cur []uint16
	for _, r := range s {
		encoded := utf16.Encode([]rune{r})
		if len(cur) > 0 && len(cur)+len(encoded) > maxUnits {
			chunks = append(chunks, cur)
			cur = nil
		}
		cur = append(cur, encoded...)
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	return chunks
}

// Typer performs incremental streaming dictation injection by diffing against
// the previously emitted text while guarding against cross-window, intra-window
// control-switch, or manual cursor-movement backspace deletion.
type Typer struct {
	mu            sync.Mutex
	backend       Backend
	targetApp     FrontApp
	expectedCaret int
	typed         string
	pending       string
	degraded      atomic.Bool
	done          bool
	aborted       atomic.Bool
	userNavigated atomic.Bool
}

// Abort immediately prevents any further OS input injection without blocking on
// an in-flight Update (safe to invoke while holding a higher-level state lock).
func (t *Typer) Abort() {
	if t != nil {
		t.aborted.Store(true)
	}
}

// MarkUserNavigated records that a physical navigation/edit key (Tab, Arrows, Home/End,
// PgUp/PgDn, Backspace, Delete) was pressed by the user during the streaming session,
// halting destructive backspaces on custom-rendered editors (Chrome/Electron/WeChat/Terminal).
func (t *Typer) MarkUserNavigated() {
	if t != nil {
		t.userNavigated.Store(true)
	}
}

func (t *Typer) canAppendToTarget() bool {
	if t.backend == nil || t.userNavigated.Load() {
		return false
	}
	cur := t.backend.FrontApplication()
	if t.targetApp.Valid() {
		if !cur.Valid() || !t.targetApp.SameTarget(cur) {
			return false
		}
		// If both snapshots carry exact caret offsets, also ensure the user hasn't moved the cursor.
		if t.targetApp.HasCaret && cur.HasCaret {
			return cur.CaretStart == cur.CaretEnd && cur.CaretStart == t.expectedCaret
		}
		return true
	}
	return true
}

func (t *Typer) canBackspaceTarget() bool {
	if t.backend == nil || t.userNavigated.Load() {
		return false
	}
	cur := t.backend.FrontApplication()
	// When OS reports exact caret offsets (Win32 Edit/RichEdit or macOS AX), enforce exact offset match.
	if t.targetApp.HasCaret || cur.HasCaret {
		return t.targetApp.SameEditLocation(cur, t.expectedCaret)
	}
	// On custom-rendered modern apps (Chrome_RenderWidgetHostHWND, VS Code, Cursor, WeChat, Terminal)
	// where EM_GETSEL / AX caret offset is unavailable (HasCaret=false), allow real-time stream-diff
	// ReplaceText as long as the exact foreground window & child FocusHandle remain unchanged and no
	// physical navigation key was pressed.
	return t.targetApp.Valid() && cur.Valid() && t.targetApp.SameTarget(cur)
}

// Update diffs text against what has already been typed and sends backspaces + new suffix.
// If focus/caret moved, Typer halts destructive edits and stores Pending() for explicit confirmation.
func (t *Typer) Update(text string) error {
	if t == nil || t.aborted.Load() {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done || t.aborted.Load() || t.backend == nil {
		return nil
	}
	if t.degraded.Load() {
		t.pending = text
		return ErrTargetFocusChanged
	}
	bs, suffix := ComputeDiff(t.typed, text)
	if bs == 0 && suffix == "" {
		return nil
	}
	if bs > 0 {
		if !t.canBackspaceTarget() {
			t.degraded.Store(true)
			t.pending = text
			return ErrTargetFocusChanged
		}
		if t.aborted.Load() {
			return nil
		}
		if ar, ok := t.backend.(AtomicReplacer); ok {
			if err := ar.ReplaceText(bs, suffix); err != nil {
				return err
			}
			t.expectedCaret = t.expectedCaret - bs + utf8.RuneCountInString(suffix)
			t.typed = text
			return nil
		}
		if err := t.backend.Backspace(bs); err != nil {
			return err
		}
		t.expectedCaret -= bs
		prefix := t.typed
		for range bs {
			_, sz := utf8.DecodeLastRuneInString(prefix)
			prefix = prefix[:len(prefix)-sz]
		}
		t.typed = prefix
	} else if !t.canAppendToTarget() {
		t.degraded.Store(true)
		t.pending = text
		return ErrTargetFocusChanged
	}
	if suffix != "" {
		if t.aborted.Load() {
			return nil
		}
		if err := t.backend.TypeText(suffix); err != nil {
			return err
		}
		t.expectedCaret += utf8.RuneCountInString(suffix)
	}
	t.typed = text
	return nil
}

// Finish locks the typer so no further updates are injected.
func (t *Typer) Finish() {
	if t == nil {
		return
	}
	t.aborted.Store(true)
	t.mu.Lock()
	t.done = true
	t.mu.Unlock()
}

// Degraded reports whether streaming diff was halted due to a target window, control,
// or caret change.
func (t *Typer) Degraded() bool {
	if t == nil {
		return false
	}
	return t.degraded.Load()
}

// Pending returns the latest uninjected full transcript when Degraded() is true.
func (t *Typer) Pending() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pending
}

// Typed returns the text currently believed to be injected in the original target location.
func (t *Typer) Typed() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.typed
}
