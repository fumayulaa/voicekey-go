package platform

import (
	"math"
	"testing"
	"time"
)

func testModCode() uint32 {
	keys := AvailableHoldKeys()
	for _, k := range keys {
		if _, _, ok := LookupModifier(k.Code); ok {
			return k.Code
		}
	}
	return 0
}

func TestComputeDiffAndUTF16Chunks(t *testing.T) {
	bs, suf := ComputeDiff("你好世界", "你好Go语言")
	if bs != 2 || suf != "Go语言" {
		t.Fatalf("got bs=%d suf=%q, want bs=2 suf=%q", bs, suf, "Go语言")
	}
	bs, suf = ComputeDiff("", "hello")
	if bs != 0 || suf != "hello" {
		t.Fatalf("got bs=%d suf=%q, want bs=0 suf=%q", bs, suf, "hello")
	}
	bs, suf = ComputeDiff("same", "same")
	if bs != 0 || suf != "" {
		t.Fatalf("got bs=%d suf=%q, want bs=0 suf=\"\"", bs, suf)
	}

	// Emoji surrogate pairs must never split across a chunk boundary.
	text := "1234567890123456789😀abcdef"
	chunks := SplitUTF16Chunks(text, MaxUTF16Chunk)
	if len(chunks) < 2 {
		t.Fatalf("expected >=2 chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if len(c) > MaxUTF16Chunk {
			t.Fatalf("chunk %d exceeds max %d: got %d", i, MaxUTF16Chunk, len(c))
		}
		last := c[len(c)-1]
		if last >= 0xD800 && last <= 0xDBFF {
			t.Fatalf("chunk %d ends with unpaired high surrogate 0x%X", i, last)
		}
	}
}

func TestHotkeyMachineHoldTapAndSwallowReplay(t *testing.T) {
	mod := testModCode()
	if mod == 0 {
		t.Skip("no modifier key defined on this platform")
	}
	flag, _, _ := LookupModifier(mod)

	var events []HotEvent
	var replays []struct {
		code uint32
		down bool
	}
	var timers []func()
	now := time.Unix(1000, 0)

	hm := NewHotkeyMachine(true, func(code uint32, down bool) {
		replays = append(replays, struct {
			code uint32
			down bool
		}{code, down})
	}, func(ev HotEvent) {
		events = append(events, ev)
	})
	hm.SetClockAndScheduler(func() time.Time { return now }, func(_ time.Duration, fn func()) {
		timers = append(timers, fn)
	})
	hm.SetConfig(HotkeyConfig{Hold: mod})

	// Press and release before 300ms -> Cancel + replay swallowed modifier press/release.
	swallowed := hm.Handle(KeyEvent{Kind: KeyModifierDown, Code: mod, Mods: flag})
	if !swallowed {
		t.Fatal("expected Windows-style modifier press to be swallowed")
	}
	now = now.Add(120 * time.Millisecond)
	hm.Handle(KeyEvent{Kind: KeyModifierUp, Code: mod, Mods: 0})
	if len(replays) != 2 || !replays[0].down || replays[1].down {
		t.Fatalf("expected down+up replay on short cancel, got %+v", replays)
	}
	if len(events) < 2 || events[0].Kind != HotPress || events[1].Kind != HotCancel {
		t.Fatalf("expected Press+Cancel, got %+v", events)
	}

	// Long press >= 300ms -> LongPress then Release.
	events = nil
	timers = nil
	hm.Handle(KeyEvent{Kind: KeyModifierDown, Code: mod, Mods: flag})
	if len(timers) != 1 {
		t.Fatalf("expected 1 scheduled timer, got %d", len(timers))
	}
	now = now.Add(350 * time.Millisecond)
	timers[0]()
	hm.Handle(KeyEvent{Kind: KeyModifierUp, Code: mod, Mods: 0})
	if len(events) != 3 || events[0].Kind != HotPress || events[1].Kind != HotLongPress || events[2].Kind != HotRelease {
		t.Fatalf("expected Press+LongPress+Release, got %+v", events)
	}
}

type fakeVolumeBackend struct {
	snap    OutputVolumeSnapshot
	present bool
	writes  int
}

func (f *fakeVolumeBackend) DefaultSnapshot() (OutputVolumeSnapshot, bool) {
	if !f.present {
		return OutputVolumeSnapshot{}, false
	}
	return f.snap.Clone(), true
}

func (f *fakeVolumeBackend) Snapshot(dev OutputVolumeSnapshot) (OutputVolumeSnapshot, bool) {
	if !f.present || !f.snap.SameDevice(dev) {
		return OutputVolumeSnapshot{}, false
	}
	return f.snap.Clone(), true
}

func (f *fakeVolumeBackend) Write(desired, expected OutputVolumeSnapshot) (OutputVolumeSnapshot, bool) {
	if !f.present || !f.snap.Matches(expected) {
		return OutputVolumeSnapshot{}, false
	}
	f.snap = desired.Clone()
	f.writes++
	return f.snap.Clone(), true
}

func TestVolumeDuckFadeYieldAndRestore(t *testing.T) {
	fb := &fakeVolumeBackend{
		present: true,
		snap: OutputVolumeSnapshot{
			DeviceID: "speaker-1",
			NativeID: 42,
			Values:   []OutputVolumeValue{{Element: 0, Value: 0.8}},
		},
	}

	st := NewDuckState(0.25)
	st.SetActive(true)

	// Run fade down until settled (must finish within VolumeMaxFadeSteps).
	for range VolumeMaxFadeSteps + 2 {
		st.Tick(fb)
	}
	if !st.DuckSettled {
		t.Fatal("expected duck state to settle after fade down")
	}
	wantTarget := float32(0.8 * 0.25)
	if math.Abs(float64(fb.snap.Values[0].Value-wantTarget)) > 0.01 {
		t.Fatalf("got ducked volume %.4f, want %.4f", fb.snap.Values[0].Value, wantTarget)
	}

	// Simulate manual user change: duck state must yield and NOT overwrite user's choice.
	fb.snap.Values[0].Value = 0.65
	st.Tick(fb)
	if !st.Yielded {
		t.Fatal("expected DuckState to yield after manual volume change")
	}
	st.SetActive(false)
	for range 5 {
		st.Tick(fb)
	}
	if math.Abs(float64(fb.snap.Values[0].Value-0.65)) > 0.001 {
		t.Fatalf("expected user volume 0.65 preserved, got %.4f", fb.snap.Values[0].Value)
	}
}
