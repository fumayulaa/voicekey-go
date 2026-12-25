package platform

import "unicode/utf16"

// MaxUTF16Chunk is macOS CGEventKeyboardSetUnicodeString's safe chunk size (20 UTF-16 units).
const MaxUTF16Chunk = 20

// ComputeDiff calculates the minimal rune-level common-prefix edit transforming prev into next.
// It returns the number of Backspace presses required and the UTF-8 suffix to inject.
func ComputeDiff(prev, next string) (backspaces int, suffix string) {
	prevRunes := []rune(prev)
	nextRunes := []rune(next)
	common := 0
	limit := min(len(prevRunes), len(nextRunes))
	for common < limit && prevRunes[common] == nextRunes[common] {
		common++
	}
	return len(prevRunes) - common, string(nextRunes[common:])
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
// the previously emitted text (matches VoiceKey's platform::Typer).
type Typer struct {
	backend Backend
	typed   string
	done    bool
}

// Update diffs text against what has already been typed and sends backspaces + new suffix.
func (t *Typer) Update(text string) error {
	if t.done || t.backend == nil {
		return nil
	}
	_, _, err := InjectDiff(t.backend, t.typed, text)
	if err == nil {
		t.typed = text
	}
	return err
}

// Finish locks the typer so no further updates are injected.
func (t *Typer) Finish() {
	t.done = true
}

// Typed returns the text currently believed to be injected.
func (t *Typer) Typed() string {
	return t.typed
}
