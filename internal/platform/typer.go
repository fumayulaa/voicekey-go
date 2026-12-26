package platform

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// MaxUTF16Chunk is macOS CGEventKeyboardSetUnicodeString's safe chunk size (20 UTF-16 units).
const MaxUTF16Chunk = 20

// ErrTargetFocusChanged indicates that the active window, edit control, or cursor/selection
// changed (or could not be verified) when a destructive backspace rewrite was requested.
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

// ComputeDiff calculates the minimal rune-level common-prefix edit transforming prev into next.
// It returns the number of Backspace presses required and the UTF-8 suffix to inject.
// AtomicReplacer is an optional Backend extension that emits backspaces and a
// UTF-8 suffix in a single OS input batch (e.g. one Win32 SendInput syscall).
type AtomicReplacer interface {
	ReplaceText(backspaces int, suffix string) error
}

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
// control-switch, or cursor-movement backspace deletion.
type Typer struct {
	backend       Backend
	targetApp     FrontApp
	expectedCaret int
	typed         string
	pending       string
	degraded      bool
	done          bool
}

func (t *Typer) canAppendToTarget() bool {
	if t.backend == nil {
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
	if t.backend == nil {
		return false
	}
	cur := t.backend.FrontApplication()
	return t.targetApp.SameEditLocation(cur, t.expectedCaret)
}

// Update diffs text against what has already been typed and sends backspaces + new suffix.
// Destructive backspaces (bs > 0) require exact edit-control AND caret/selection verification;
// if focus/caret moved or cannot be verified, Typer halts destructive edits and stores Pending()
// for explicit user confirmation.
func (t *Typer) Update(text string) error {
	if t.done || t.backend == nil {
		return nil
	}
	if t.degraded {
		t.pending = text
		return ErrTargetFocusChanged
	}
	bs, suffix := ComputeDiff(t.typed, text)
	if bs == 0 && suffix == "" {
		return nil
	}
	if bs > 0 {
		if !t.canBackspaceTarget() {
			t.degraded = true
			t.pending = text
			return ErrTargetFocusChanged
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
		t.degraded = true
		t.pending = text
		return ErrTargetFocusChanged
	}
	if suffix != "" {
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
	t.done = true
}

// Degraded reports whether streaming diff was halted due to a target window, control,
// or caret change (or unverifiable caret during a destructive backspace).
func (t *Typer) Degraded() bool {
	return t.degraded
}

// Pending returns the latest uninjected full transcript when Degraded() is true.
func (t *Typer) Pending() string {
	return t.pending
}

// Typed returns the text currently believed to be injected in the original target location.
func (t *Typer) Typed() string {
	return t.typed
}
