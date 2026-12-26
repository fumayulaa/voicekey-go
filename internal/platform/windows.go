//go:build windows

package platform

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	whKeyboardLL = 13
	hcAction     = 0

	wmKeyDown    = 0x0100
	wmKeyUp      = 0x0101
	wmSysKeyDown = 0x0104
	wmSysKeyUp   = 0x0105
	wmQuit       = 0x0012
	emGetSel     = 0x00B0
	pmRemove     = 0x0001

	inputKeyboard    = 1
	keyeventfKeyUp   = 0x0002
	keyeventfUnicode = 0x0004

	vkBack    = 0x08
	vkReturn  = 0x0D
	vkEscape  = 0x1B
	vkUp      = 0x26
	vkDown    = 0x28
	vkControl = 0x11
	vkV       = 0x56

	cfBitmap         = 2
	cfMetafilePict   = 3
	cfPalette        = 9
	cfUnicodeText    = 13
	cfEnhMetafile    = 14
	cfDspBitmap      = 0x0082
	cfDspMetafile    = 0x0083
	cfDspEnhMetafile = 0x008E

	gmemMoveable     = 0x0002
	hwndMessage      = ^uintptr(2) // HWND_MESSAGE = (HWND)-3
	smtoAbortIfHung  = 0x0002
	mapvkVKToChar    = 2
	tokenElevation   = 20
	coinitApartment  = 0x2
	clsctxAll        = 23
	eRender          = 0
	eMultimedia      = 1
	processQueryInfo = 0x1000

	maxClipboardSnapshotBytes = 32 * 1024 * 1024
)

type kbdLLHookStruct struct {
	vkCode      uint32
	scanCode    uint32
	flags       uint32
	time        uint32
	dwExtraInfo uintptr
}

type winPoint struct {
	x, y int32
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
}

type winRect struct {
	left, top, right, bottom int32
}

type winGUIThreadInfo struct {
	cbSize        uint32
	flags         uint32
	hwndActive    uintptr
	hwndFocus     uintptr
	hwndCapture   uintptr
	hwndMenuOwner uintptr
	hwndMoveSize  uintptr
	hwndCaret     uintptr
	rcCaret       winRect
}

type keybdInput struct {
	wVk         uint16
	wScan       uint16
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type winInput struct {
	typ uint32
	_   uint32
	ki  keybdInput
	pad [8]byte
}

type winClipboardEntry struct {
	format uint32
	data   []byte
}

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	ole32    = windows.NewLazySystemDLL("ole32.dll")
	advapi32 = windows.NewLazySystemDLL("advapi32.dll")

	procSetWindowsHookExW     = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx   = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx        = user32.NewProc("CallNextHookEx")
	procGetMessageW           = user32.NewProc("GetMessageW")
	procPeekMessageW          = user32.NewProc("PeekMessageW")
	procTranslateMessage      = user32.NewProc("TranslateMessage")
	procDispatchMessageW      = user32.NewProc("DispatchMessageW")
	procPostThreadMessageW    = user32.NewProc("PostThreadMessageW")
	procSendInput             = user32.NewProc("SendInput")
	procGetAsyncKeyState      = user32.NewProc("GetAsyncKeyState")
	procMapVirtualKeyW        = user32.NewProc("MapVirtualKeyW")
	procGetForegroundWindow   = user32.NewProc("GetForegroundWindow")
	procSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procGetWindowThreadPID    = user32.NewProc("GetWindowThreadProcessId")
	procGetGUIThreadInfo      = user32.NewProc("GetGUIThreadInfo")
	procClientToScreen        = user32.NewProc("ClientToScreen")
	procSendMessageTimeoutW   = user32.NewProc("SendMessageTimeoutW")
	procGetClassNameW         = user32.NewProc("GetClassNameW")
	procCreateWindowExW       = user32.NewProc("CreateWindowExW")
	procOpenClipboard         = user32.NewProc("OpenClipboard")
	procCloseClipboard        = user32.NewProc("CloseClipboard")
	procEmptyClipboard        = user32.NewProc("EmptyClipboard")
	procEnumClipboardFormats  = user32.NewProc("EnumClipboardFormats")
	procGetClipboardData      = user32.NewProc("GetClipboardData")
	procSetClipboardData      = user32.NewProc("SetClipboardData")
	procGetClipboardSeqNumber = user32.NewProc("GetClipboardSequenceNumber")
	procGlobalAlloc           = kernel32.NewProc("GlobalAlloc")
	procGlobalLock            = kernel32.NewProc("GlobalLock")
	procGlobalUnlock          = kernel32.NewProc("GlobalUnlock")
	procGlobalFree            = kernel32.NewProc("GlobalFree")
	procGlobalSize            = kernel32.NewProc("GlobalSize")
	procGetModuleHandleW      = kernel32.NewProc("GetModuleHandleW")
	procGetCurrentThreadID    = kernel32.NewProc("GetCurrentThreadId")
	procCoInitializeEx        = ole32.NewProc("CoInitializeEx")
	procCoUninitialize        = ole32.NewProc("CoUninitialize")
	procCoCreateInstance      = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree         = ole32.NewProc("CoTaskMemFree")
	procOpenProcessToken      = advapi32.NewProc("OpenProcessToken")
	procGetTokenInformation   = advapi32.NewProc("GetTokenInformation")

	winCallbackOnce         sync.Once
	winLLCallbackPtr        uintptr
	winClipWorkerOnce       sync.Once
	winClipJobCh            chan func(hwnd uintptr)
	winClipInitErr          error
	winHookMu               sync.Mutex
	winActiveHook           HookFunc
	winKeyDown              [256]bool
	winHookHandle           atomic.Uintptr
	clsidMMDeviceEnumerator = windows.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator  = windows.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioEndpointVolume = windows.GUID{Data1: 0x5CDF2C82, Data2: 0x841E, Data3: 0x4546, Data4: [8]byte{0x97, 0x22, 0x0C, 0xF7, 0x40, 0x78, 0x22, 0x9A}}
)

func initWinLLCallback() {
	winCallbackOnce.Do(func() {
		winLLCallbackPtr = windows.NewCallback(winLLKeyboardProc)
	})
}

// runOnWinClipboardThread executes fn on a dedicated single OS thread that owns
// the message-only clipboard HWND and pumps pending window messages, guaranteeing
// Win32 thread-affinity invariants across SnapshotAndWrite and delayed Restore.
func runOnWinClipboardThread(fn func(hwnd uintptr) error) error {
	winClipWorkerOnce.Do(func() {
		winClipJobCh = make(chan func(hwnd uintptr), 32)
		ready := make(chan error, 1)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()

			cls, _ := windows.UTF16PtrFromString("STATIC")
			title, _ := windows.UTF16PtrFromString("VoiceKeyClipboardOwner")
			hMod, _, _ := procGetModuleHandleW.Call(0)
			hwnd, _, callErr := procCreateWindowExW.Call(
				0,
				uintptr(unsafe.Pointer(cls)),
				uintptr(unsafe.Pointer(title)),
				0,
				0, 0, 0, 0,
				hwndMessage,
				0,
				hMod,
				0,
			)
			if hwnd == 0 {
				ready <- fmt.Errorf("platform/windows: failed creating message-only clipboard owner window: %w", callErr)
				return
			}
			ready <- nil

			pumpMessages := func() {
				var msg winMsg
				for range 64 {
					r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmRemove)
					if r == 0 {
						break
					}
					_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
					_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
				}
			}

			for job := range winClipJobCh {
				pumpMessages()
				job(hwnd)
				pumpMessages()
			}
		}()
		winClipInitErr = <-ready
	})
	if winClipInitErr != nil {
		return winClipInitErr
	}
	done := make(chan error, 1)
	winClipJobCh <- func(hwnd uintptr) {
		done <- fn(hwnd)
	}
	return <-done
}

func isNonHGlobalClipboardFormat(cf uint32) bool {
	switch cf {
	case cfBitmap, cfMetafilePict, cfPalette, cfEnhMetafile, cfDspBitmap, cfDspMetafile, cfDspEnhMetafile:
		return true
	default:
		return cf >= 0x0300 && cf <= 0x03FF
	}
}

// IsHotkeyHookActive reports whether the low-level keyboard hook is currently installed.
func IsHotkeyHookActive() bool {
	return winHookHandle.Load() != 0
}

func winLLKeyboardProc(code int32, wParam, lParam uintptr) uintptr {
	if code == hcAction && lParam != 0 {
		k := (*kbdLLHookStruct)(unsafe.Pointer(lParam))
		vk, ignore := NormalizeWinLLKey(k.vkCode, k.scanCode, k.flags)
		if !ignore && k.dwExtraInfo != MagicUserData && vk < 256 {
			msg := uint32(wParam)
			pressed := msg == wmKeyDown || msg == wmSysKeyDown
			_, _, isMod := LookupModifier(vk)

			const llkhfInjected uint32 = 0x10
			isInjected := (k.flags & llkhfInjected) != 0
			winHookMu.Lock()
			if pressed && !isInjected {
				// Resync modifier table against physical state (including on modifier presses) so UAC /
				// elevated-window switches never leave stale modifiers stuck. Skip when LLKHF_INJECTED
				// is set so remote desktop / software KVM injected modifiers are not cleared prematurely.
				for _, mvk := range []uint16{0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5, 0x5B, 0x5C} {
					if uint32(mvk) != vk && winKeyDown[mvk] && !isWinKeyPhysicallyDown(mvk) {
						winKeyDown[mvk] = false
					}
				}
			}
			repeat := pressed && winKeyDown[vk]
			winKeyDown[vk] = pressed
			mods := winModsFromDown(&winKeyDown)
			fn := winActiveHook
			winHookMu.Unlock()

			var kind KeyKind
			var chars string
			if isMod {
				if pressed {
					kind = KeyModifierDown
				} else {
					kind = KeyModifierUp
				}
			} else if pressed {
				kind = KeyDown
				c, _, _ := procMapVirtualKeyW.Call(uintptr(vk), mapvkVKToChar)
				if ch := rune(c & 0x7FFF); ch != 0 {
					chars = string(ch)
				}
			} else {
				kind = KeyUp
			}

			if fn != nil && fn(KeyEvent{Kind: kind, Code: vk, Mods: mods, Repeat: repeat, Chars: chars}) {
				return 1
			}
		}
	}
	ret, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
	return ret
}

func winModsFromDown(down *[256]bool) uint8 {
	var m uint8
	if down[0xA2] || down[0xA3] {
		m |= ModCtrl
	}
	if down[0xA4] || down[0xA5] {
		m |= ModAlt
	}
	if down[0xA0] || down[0xA1] {
		m |= ModShift
	}
	if down[0x5B] || down[0x5C] {
		m |= ModMeta
	}
	return m
}

type windowsBackend struct {
	vol       *windowsVolumeBackend
	clipLease ClipboardLease[[]winClipboardEntry]
}

func newPlatformBackend() Backend {
	return &windowsBackend{vol: &windowsVolumeBackend{}}
}

func (b *windowsBackend) StartHotkeyListener(ctx context.Context, fn HookFunc) error {
	initWinLLCallback()
	winHookMu.Lock()
	winActiveHook = fn
	winHookMu.Unlock()

	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		tid, _, _ := procGetCurrentThreadID.Call()
		hMod, _, _ := procGetModuleHandleW.Call(0)
		hhk, _, callErr := procSetWindowsHookExW.Call(whKeyboardLL, winLLCallbackPtr, hMod, 0)
		if hhk == 0 {
			ready <- fmt.Errorf("platform/windows: SetWindowsHookExW(WH_KEYBOARD_LL) failed: %w", callErr)
			return
		}
		winHookHandle.Store(hhk)
		ready <- nil
		defer func() {
			winHookHandle.Store(0)
			_, _, _ = procUnhookWindowsHookEx.Call(hhk)
		}()

		go func() {
			<-ctx.Done()
			_, _, _ = procPostThreadMessageW.Call(tid, wmQuit, 0, 0)
		}()

		var msg winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()
	return <-ready
}

func makeKeyInput(vk, scan uint16, flags uint32) winInput {
	return winInput{
		typ: inputKeyboard,
		ki: keybdInput{
			wVk:         vk,
			wScan:       scan,
			dwFlags:     flags,
			dwExtraInfo: MagicUserData,
		},
	}
}

func sendWinInputs(inputs []winInput) error {
	if len(inputs) == 0 {
		return nil
	}
	sent, _, callErr := procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(inputs[0]),
	)
	return VerifyInjectedInputCount(len(inputs), int(sent), callErr)
}

func (b *windowsBackend) InjectKey(code uint32, down bool) error {
	var flags uint32
	if !down {
		flags = keyeventfKeyUp
	}
	return sendWinInputs([]winInput{makeKeyInput(uint16(code), 0, flags)})
}

func (b *windowsBackend) Backspace(n int) error {
	if n <= 0 {
		return nil
	}
	inputs := make([]winInput, 0, n*2)
	for range n {
		inputs = append(inputs,
			makeKeyInput(vkBack, 0, 0),
			makeKeyInput(vkBack, 0, keyeventfKeyUp),
		)
	}
	return sendWinInputs(inputs)
}


// ReplaceText atomically emits backspaces followed by UTF-16 KEYEVENTF_UNICODE
// keystrokes in a single Win32 SendInput syscall (zero inter-call flicker).
func (b *windowsBackend) ReplaceText(backspaces int, suffix string) error {
	if backspaces < 0 {
		backspaces = 0
	}
	if backspaces == 0 && suffix == "" {
		return nil
	}
	var units []uint16
	if suffix != "" {
		units = utf16.Encode([]rune(suffix))
	}
	inputs := make([]winInput, 0, (backspaces+len(units))*2)
	for range backspaces {
		inputs = append(inputs,
			makeKeyInput(vkBack, 0, 0),
			makeKeyInput(vkBack, 0, keyeventfKeyUp),
		)
	}
	for _, u := range units {
		inputs = append(inputs,
			makeKeyInput(0, u, keyeventfUnicode),
			makeKeyInput(0, u, keyeventfUnicode|keyeventfKeyUp),
		)
	}
	return sendWinInputs(inputs)
}

func (b *windowsBackend) TypeText(text string) error {
	if text == "" {
		return nil
	}
	if IsTargetBlockedByUIPI() {
		return errors.New("目标窗口以管理员权限运行（UIPI 隔离），请以管理员身份运行 VoiceKey")
	}
	units := utf16.Encode([]rune(text))
	inputs := make([]winInput, 0, len(units)*2)
	for _, u := range units {
		inputs = append(inputs,
			makeKeyInput(0, u, keyeventfUnicode),
			makeKeyInput(0, u, keyeventfUnicode|keyeventfKeyUp),
		)
	}
	if err := sendWinInputs(inputs); err != nil {
		if IsTargetBlockedByUIPI() {
			return errors.New("目标窗口以管理员权限运行（UIPI 隔离），请以管理员身份运行 VoiceKey")
		}
		return err
	}
	return nil
}

func winClipboardSeq() uint64 {
	seq, _, _ := procGetClipboardSeqNumber.Call()
	return uint64(seq)
}

func isWinKeyPhysicallyDown(vk uint16) bool {
	st, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
	return uint16(st)&0x8000 != 0
}

func (b *windowsBackend) PasteText(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	if IsTargetBlockedByUIPI() {
		return errors.New("目标窗口以管理员权限运行（UIPI 隔离），请以管理员身份运行 VoiceKey")
	}

	leaseGen, writeSeq, err := b.clipLease.ExecutePasteLocked(
		func(shouldSnapshot func(uint64) bool) ([]winClipboardEntry, uint64, error) {
			var snap []winClipboardEntry
			var seq uint64
			err := runOnWinClipboardThread(func(hwnd uintptr) error {
				var ierr error
				snap, seq, ierr = winSnapshotAndWriteClipboardLocked(hwnd, text, shouldSnapshot)
				return ierr
			})
			return snap, seq, err
		},
	)
	if err != nil {
		return err
	}

	// Brief settle pause so remote desktop / clipboard sync tools observe the updated
	// clipboard sequence before Ctrl+V is injected.
	time.Sleep(15 * time.Millisecond)

	// Guard against residual Alt / Shift / Win modifier states (e.g. immediately after
	// releasing Right Alt hold-to-talk, including remote-injected states) turning Ctrl+V into Ctrl+Alt+V.
	winHookMu.Lock()
	downSnap := winKeyDown
	winHookMu.Unlock()
	inputs := make([]winInput, 0, 12)
	for _, modVK := range []uint16{0xA2, 0xA3, 0xA4, 0xA5, 0xA0, 0xA1, 0x5B, 0x5C} {
		if isWinKeyPhysicallyDown(modVK) || downSnap[modVK] {
			inputs = append(inputs, makeKeyInput(modVK, 0, keyeventfKeyUp))
		}
	}
	inputs = append(inputs,
		makeKeyInput(vkControl, 0, 0),
		makeKeyInput(vkV, 0, 0),
		makeKeyInput(vkV, 0, keyeventfKeyUp),
		makeKeyInput(vkControl, 0, keyeventfKeyUp),
	)

	if sendErr := sendWinInputs(inputs); sendErr != nil {
		_ = b.clipLease.CompleteRestore(leaseGen, writeSeq, func(expectedSeq uint64, orig []winClipboardEntry) error {
			return runOnWinClipboardThread(func(hwnd uintptr) error {
				return winRestoreClipboardSnapshotIfSeq(hwnd, expectedSeq, orig)
			})
		})
		if IsTargetBlockedByUIPI() {
			return errors.New("目标窗口以管理员权限运行（UIPI 隔离），请以管理员身份运行 VoiceKey")
		}
		return sendErr
	}

	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(PasteRestoreDelay):
		}
		_ = b.clipLease.CompleteRestore(leaseGen, writeSeq, func(expectedSeq uint64, orig []winClipboardEntry) error {
			return runOnWinClipboardThread(func(hwnd uintptr) error {
				return winRestoreClipboardSnapshotIfSeq(hwnd, expectedSeq, orig)
			})
		})
	}()
	return nil
}

func winOpenClipboardChecked(hwnd uintptr) error {
	for attempt := 0; attempt < 8; attempt++ {
		r, _, callErr := procOpenClipboard.Call(hwnd)
		if r != 0 {
			return nil
		}
		if attempt == 7 {
			return fmt.Errorf("platform/windows: OpenClipboard failed: %w", callErr)
		}
		time.Sleep(12 * time.Millisecond)
	}
	return fmt.Errorf("platform/windows: OpenClipboard failed")
}

func winSnapshotAndWriteClipboardLocked(hwnd uintptr, text string, shouldSnapshot func(uint64) bool) ([]winClipboardEntry, uint64, error) {
	if err := winOpenClipboardChecked(hwnd); err != nil {
		return nil, 0, err
	}
	defer procCloseClipboard.Call()

	// Check current sequence number INSIDE OpenClipboard(hwnd) so no external copy can slip in.
	needSnapshot := shouldSnapshot(winClipboardSeq())
	var saved []winClipboardEntry
	if needSnapshot {
		var totalBytes uintptr
		for fmtID := uint32(0); ; {
			next, _, _ := procEnumClipboardFormats.Call(uintptr(fmtID))
			if next == 0 {
				break
			}
			fmtID = uint32(next)
			// Skip GDI handle formats (CF_BITMAP, CF_ENHMETAFILE, CF_PALETTE): Windows
			// automatically re-synthesizes CF_BITMAP from HGLOBAL CF_DIB / CF_DIBV5 on restore!
			if isNonHGlobalClipboardFormat(fmtID) {
				continue
			}
			hData, _, _ := procGetClipboardData.Call(uintptr(fmtID))
			if hData == 0 {
				continue
			}
			sz, _, _ := procGlobalSize.Call(hData)
			if sz == 0 || totalBytes+sz > maxClipboardSnapshotBytes {
				continue
			}
			ptr, _, _ := procGlobalLock.Call(hData)
			if ptr == 0 {
				continue
			}
			buf := make([]byte, sz)
			copy(buf, unsafe.Slice((*byte)(unsafe.Pointer(ptr)), sz))
			_, _, _ = procGlobalUnlock.Call(hData)
			totalBytes += sz
			saved = append(saved, winClipboardEntry{format: fmtID, data: buf})
		}
	}

	u16, err := windows.UTF16FromString(text)
	if err != nil {
		return nil, 0, err
	}
	bytesLen := uintptr(len(u16) * 2)
	hMem, _, allocErr := procGlobalAlloc.Call(gmemMoveable, bytesLen)
	if hMem == 0 {
		return nil, 0, fmt.Errorf("platform/windows: GlobalAlloc failed: %w", allocErr)
	}
	ptr, _, lockErr := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return nil, 0, fmt.Errorf("platform/windows: GlobalLock failed: %w", lockErr)
	}
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16)), u16)
	_, _, _ = procGlobalUnlock.Call(hMem)

	if emp, _, empErr := procEmptyClipboard.Call(); emp == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return nil, 0, fmt.Errorf("platform/windows: EmptyClipboard failed: %w", empErr)
	}
	res, _, setErr := procSetClipboardData.Call(cfUnicodeText, hMem)
	if res == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return nil, 0, fmt.Errorf("platform/windows: SetClipboardData failed: %w", setErr)
	}
	postSeq := winClipboardSeq()
	return saved, postSeq, nil
}

func winRestoreClipboardSnapshotIfSeq(hwnd uintptr, expectedSeq uint64, saved []winClipboardEntry) error {
	if err := winOpenClipboardChecked(hwnd); err != nil {
		return err
	}
	defer procCloseClipboard.Call()

	if winClipboardSeq() != expectedSeq {
		return nil
	}

	if emp, _, empErr := procEmptyClipboard.Call(); emp == 0 {
		return fmt.Errorf("platform/windows: EmptyClipboard restore failed: %w", empErr)
	}
	for _, entry := range saved {
		if len(entry.data) == 0 {
			continue
		}
		hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(len(entry.data)))
		if hMem == 0 {
			continue
		}
		ptr, _, _ := procGlobalLock.Call(hMem)
		if ptr == 0 {
			_, _, _ = procGlobalFree.Call(hMem)
			continue
		}
		copy(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), len(entry.data)), entry.data)
		_, _, _ = procGlobalUnlock.Call(hMem)
		if res, _, _ := procSetClipboardData.Call(uintptr(entry.format), hMem); res == 0 {
			_, _, _ = procGlobalFree.Call(hMem)
		}
	}
	return nil
}

func (b *windowsBackend) IsAccessibilityGranted() bool { return true }
func (b *windowsBackend) RequestAccessibility() bool   { return true }
func (b *windowsBackend) IsSecureInputActive() bool    { return false }

func (b *windowsBackend) FrontApplication() FrontApp {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return FrontApp{}
	}
	var pid uint32
	tid, _, _ := procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	app := FrontApp{PID: int(pid), Handle: hwnd}
	if tid != 0 {
		var gui winGUIThreadInfo
		gui.cbSize = uint32(unsafe.Sizeof(gui))
		if ok, _, _ := procGetGUIThreadInfo.Call(tid, uintptr(unsafe.Pointer(&gui))); ok != 0 {
			if gui.hwndFocus != 0 {
				app.FocusHandle = gui.hwndFocus
				var selStart, selEnd uint32
				var msgRes uintptr
				r, _, _ := procSendMessageTimeoutW.Call(
					gui.hwndFocus,
					emGetSel,
					uintptr(unsafe.Pointer(&selStart)),
					uintptr(unsafe.Pointer(&selEnd)),
					smtoAbortIfHung,
					25,
					uintptr(unsafe.Pointer(&msgRes)),
				)
				var clsBuf [64]uint16
				nCls, _, _ := procGetClassNameW.Call(gui.hwndFocus, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
				clsName := ""
				if nCls > 0 {
					clsName = strings.ToLower(windows.UTF16ToString(clsBuf[:nCls]))
				}
				if cs, ce, ok := EvalWin32EditSelection(r != 0, clsName, selStart, selEnd, msgRes); ok {
					app.CaretStart = cs
					app.CaretEnd = ce
					app.HasCaret = true
				}
			}
		}
	}
	return app
}

func (b *windowsBackend) RestoreFrontApp(app FrontApp) error {
	if app.Handle != 0 {
		_, _, _ = procSetForegroundWindow.Call(app.Handle)
	}
	return nil
}

func (b *windowsBackend) Caret() (CaretRect, bool) {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return CaretRect{}, false
	}
	var pid uint32
	tid, _, _ := procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if tid == 0 {
		return CaretRect{}, false
	}
	var gui winGUIThreadInfo
	gui.cbSize = uint32(unsafe.Sizeof(gui))
	if ok, _, _ := procGetGUIThreadInfo.Call(tid, uintptr(unsafe.Pointer(&gui))); ok != 0 && gui.hwndCaret != 0 {
		w := gui.rcCaret.right - gui.rcCaret.left
		h := gui.rcCaret.bottom - gui.rcCaret.top
		if w >= 0 && h >= 0 && w+h > 0 {
			pt := winPoint{x: gui.rcCaret.left, y: gui.rcCaret.top}
			if ok2, _, _ := procClientToScreen.Call(gui.hwndCaret, uintptr(unsafe.Pointer(&pt))); ok2 != 0 {
				return CaretRect{
					X:        float64(pt.x),
					Y:        float64(pt.y),
					W:        float64(w),
					H:        float64(h),
					Physical: true,
				}, true
			}
		}
	}
	return CaretRect{}, false
}

func (b *windowsBackend) Volume() VolumeBackend { return b.vol }

// IsProcessElevated reports whether the current VoiceKey process holds an elevated (Admin) token.
func IsProcessElevated() bool {
	tok := windows.GetCurrentProcessToken()
	var elev uint32
	var retLen uint32
	r, _, _ := procGetTokenInformation.Call(uintptr(tok), tokenElevation, uintptr(unsafe.Pointer(&elev)), unsafe.Sizeof(elev), uintptr(unsafe.Pointer(&retLen)))
	return r != 0 && elev != 0
}

// IsTargetBlockedByUIPI reports true when VoiceKey is non-elevated and the foreground window is elevated.
func IsTargetBlockedByUIPI() bool {
	return !IsProcessElevated() && IsTargetElevated()
}

// IsTargetElevated checks whether the foreground window belongs to an elevated process (UIPI).
func IsTargetElevated() bool {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return false
	}
	var pid uint32
	_, _, _ = procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return false
	}
	hProc, err := windows.OpenProcess(processQueryInfo, false, pid)
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(hProc)
	var tok windows.Token
	r, _, openErr := procOpenProcessToken.Call(uintptr(hProc), windows.TOKEN_QUERY, uintptr(unsafe.Pointer(&tok)))
	if r == 0 {
		// PROCESS_QUERY_LIMITED_INFORMATION succeeds on elevated targets from a Medium-IL
		// process, while OpenProcessToken(TOKEN_QUERY) fails with ERROR_ACCESS_DENIED.
		return errors.Is(openErr, windows.ERROR_ACCESS_DENIED)
	}
	defer tok.Close()
	var elev uint32
	var retLen uint32
	r, _, _ = procGetTokenInformation.Call(uintptr(tok), tokenElevation, uintptr(unsafe.Pointer(&elev)), unsafe.Sizeof(elev), uintptr(unsafe.Pointer(&retLen)))
	return r != 0 && elev != 0
}

type comVtbl struct {
	queryInterface uintptr
	addRef         uintptr
	release        uintptr
}

type iUnknown struct {
	vtbl *comVtbl
}

type iMMDeviceEnumeratorVtbl struct {
	comVtbl
	enumAudioEndpoints                     uintptr
	getDefaultAudioEndpoint                uintptr
	getDevice                              uintptr
	registerEndpointNotificationCallback   uintptr
	unregisterEndpointNotificationCallback uintptr
}

type iMMDeviceVtbl struct {
	comVtbl
	activate          uintptr
	openPropertyStore uintptr
	getId             uintptr
	getState          uintptr
}

type iAudioEndpointVolumeVtbl struct {
	comVtbl
	registerControlChangeNotify   uintptr
	unregisterControlChangeNotify uintptr
	getChannelCount               uintptr
	setMasterVolumeLevel          uintptr
	setMasterVolumeLevelScalar    uintptr
	getMasterVolumeLevel          uintptr
	getMasterVolumeLevelScalar    uintptr
	setChannelVolumeLevel         uintptr
	setChannelVolumeLevelScalar   uintptr
	getChannelVolumeLevel         uintptr
	getChannelVolumeLevelScalar   uintptr
	setMute                       uintptr
	getMute                       uintptr
}

type windowsVolumeBackend struct{}

func comRelease(obj unsafe.Pointer) {
	if obj == nil {
		return
	}
	unk := (*iUnknown)(obj)
	_, _, _ = syscall.SyscallN(unk.vtbl.release, uintptr(obj))
}

func (v *windowsVolumeBackend) withDefaultEndpoint(fn func(deviceID string, epv unsafe.Pointer, vtbl *iAudioEndpointVolumeVtbl) (OutputVolumeSnapshot, bool)) (OutputVolumeSnapshot, bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, coinitApartment)
	if hr == 0 || hr == 1 {
		defer procCoUninitialize.Call()
	}

	var enumPtr unsafe.Pointer
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)),
		0,
		clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)),
		uintptr(unsafe.Pointer(&enumPtr)),
	)
	if hr != 0 || enumPtr == nil {
		return OutputVolumeSnapshot{}, false
	}
	defer comRelease(enumPtr)

	enumVtbl := (*iMMDeviceEnumeratorVtbl)(unsafe.Pointer((*iUnknown)(enumPtr).vtbl))
	var devPtr unsafe.Pointer
	hr, _, _ = syscall.SyscallN(enumVtbl.getDefaultAudioEndpoint, uintptr(enumPtr), eRender, eMultimedia, uintptr(unsafe.Pointer(&devPtr)))
	if hr != 0 || devPtr == nil {
		return OutputVolumeSnapshot{}, false
	}
	defer comRelease(devPtr)

	devVtbl := (*iMMDeviceVtbl)(unsafe.Pointer((*iUnknown)(devPtr).vtbl))
	var idPtr *uint16
	hr, _, _ = syscall.SyscallN(devVtbl.getId, uintptr(devPtr), uintptr(unsafe.Pointer(&idPtr)))
	if hr != 0 || idPtr == nil {
		return OutputVolumeSnapshot{}, false
	}
	deviceID := windows.UTF16PtrToString(idPtr)
	_, _, _ = procCoTaskMemFree.Call(uintptr(unsafe.Pointer(idPtr)))

	var epvPtr unsafe.Pointer
	hr, _, _ = syscall.SyscallN(
		devVtbl.activate,
		uintptr(devPtr),
		uintptr(unsafe.Pointer(&iidIAudioEndpointVolume)),
		clsctxAll,
		0,
		uintptr(unsafe.Pointer(&epvPtr)),
	)
	if hr != 0 || epvPtr == nil {
		return OutputVolumeSnapshot{}, false
	}
	defer comRelease(epvPtr)

	epvVtbl := (*iAudioEndpointVolumeVtbl)(unsafe.Pointer((*iUnknown)(epvPtr).vtbl))
	return fn(deviceID, epvPtr, epvVtbl)
}

func (v *windowsVolumeBackend) DefaultSnapshot() (OutputVolumeSnapshot, bool) {
	return v.withDefaultEndpoint(func(deviceID string, epv unsafe.Pointer, vtbl *iAudioEndpointVolumeVtbl) (OutputVolumeSnapshot, bool) {
		var level float32
		hr, _, _ := syscall.SyscallN(vtbl.getMasterVolumeLevelScalar, uintptr(epv), uintptr(unsafe.Pointer(&level)))
		if hr != 0 {
			return OutputVolumeSnapshot{}, false
		}
		var muted int32
		hrMute, _, _ := syscall.SyscallN(vtbl.getMute, uintptr(epv), uintptr(unsafe.Pointer(&muted)))
		return OutputVolumeSnapshot{
			DeviceID: deviceID,
			NativeID: 0,
			HasMuted: hrMute == 0,
			Muted:    muted != 0,
			Values:   []OutputVolumeValue{{Element: 0, Value: level}},
		}, true
	})
}

func (v *windowsVolumeBackend) Snapshot(device OutputVolumeSnapshot) (OutputVolumeSnapshot, bool) {
	snap, ok := v.DefaultSnapshot()
	if !ok || !snap.SameDevice(device) {
		return OutputVolumeSnapshot{}, false
	}
	return snap, true
}

func (v *windowsVolumeBackend) Write(desired, expected OutputVolumeSnapshot) (OutputVolumeSnapshot, bool) {
	if len(desired.Values) == 0 {
		return OutputVolumeSnapshot{}, false
	}
	return v.withDefaultEndpoint(func(deviceID string, epv unsafe.Pointer, vtbl *iAudioEndpointVolumeVtbl) (OutputVolumeSnapshot, bool) {
		if deviceID != expected.DeviceID {
			return OutputVolumeSnapshot{}, false
		}
		var cur float32
		hr, _, _ := syscall.SyscallN(vtbl.getMasterVolumeLevelScalar, uintptr(epv), uintptr(unsafe.Pointer(&cur)))
		if hr != 0 {
			return OutputVolumeSnapshot{}, false
		}
		if len(expected.Values) > 0 && absDiff(cur, expected.Values[0].Value) > VolumeEpsilon {
			return OutputVolumeSnapshot{}, false
		}
		target := clamp01(desired.Values[0].Value)
		hr, _, _ = syscall.SyscallN(vtbl.setMasterVolumeLevelScalar, uintptr(epv), uintptr(mathFloat32Bits(target)), 0)
		if hr != 0 {
			return OutputVolumeSnapshot{}, false
		}
		var actual float32
		hr, _, _ = syscall.SyscallN(vtbl.getMasterVolumeLevelScalar, uintptr(epv), uintptr(unsafe.Pointer(&actual)))
		if hr != 0 {
			return OutputVolumeSnapshot{}, false
		}
		var muted int32
		hrMute, _, _ := syscall.SyscallN(vtbl.getMute, uintptr(epv), uintptr(unsafe.Pointer(&muted)))
		return OutputVolumeSnapshot{
			DeviceID: deviceID,
			NativeID: 0,
			HasMuted: hrMute == 0,
			Muted:    muted != 0,
			Values:   []OutputVolumeValue{{Element: 0, Value: actual}},
		}, true
	})
}

func absDiff(a, b float32) float32 {
	if a > b {
		return a - b
	}
	return b - a
}

func mathFloat32Bits(f float32) uint32 {
	return *(*uint32)(unsafe.Pointer(&f))
}

var winModifiers = map[uint32]struct {
	flag uint8
	name string
}{
	0xA0: {ModShift, "左 Shift"},
	0xA1: {ModShift, "右 Shift"},
	0xA2: {ModCtrl, "左 Ctrl"},
	0xA3: {ModCtrl, "右 Ctrl"},
	0xA4: {ModAlt, "左 Alt"},
	0xA5: {ModAlt, "右 Alt"},
	0x5B: {ModMeta, "左 Win"},
	0x5C: {ModMeta, "右 Win"},
}

func LookupModifier(code uint32) (uint8, string, bool) {
	m, ok := winModifiers[code]
	return m.flag, m.name, ok
}

func LookupSpecial(code uint32) Special {
	switch code {
	case vkEscape:
		return SpecialEscape
	case vkReturn:
		return SpecialEnter
	case vkUp:
		return SpecialUp
	case vkDown:
		return SpecialDown
	case 0x09:
		return SpecialTab
	case 0x30, 0x60:
		return SpecialDigit0
	case 0x31, 0x61:
		return SpecialDigit1
	case 0x32, 0x62:
		return SpecialDigit2
	case 0x33, 0x63:
		return SpecialDigit3
	case 0x34, 0x64:
		return SpecialDigit4
	case 0x35, 0x65:
		return SpecialDigit5
	case 0x36, 0x66:
		return SpecialDigit6
	case 0x37, 0x67:
		return SpecialDigit7
	case 0x38, 0x68:
		return SpecialDigit8
	case 0x39, 0x69:
		return SpecialDigit9
	default:
		return SpecialNone
	}
}

// IsNavigationKey reports whether code moves the text caret or switches focused fields.
func IsNavigationKey(code uint32) bool {
	switch code {
	case 0x08, 0x09, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27, 0x28, 0x2E:
		return true
	default:
		return false
	}
}

func SpecialKeyName(code uint32) (string, bool) {
	switch code {
	case 0x0D:
		return "Enter", true
	case 0x09:
		return "Tab", true
	case 0x20:
		return "Space", true
	case 0x08:
		return "Backspace", true
	case 0x1B:
		return "Esc", true
	case 0x26:
		return "↑", true
	case 0x28:
		return "↓", true
	default:
		if code >= 0x70 && code <= 0x87 {
			return "F" + itoaSmall(int(code-0x6F)), true
		}
		return "", false
	}
}

func itoaSmall(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return string([]rune{rune('0' + n/10), rune('0' + n%10)})
}

func IsFunctionKey(code uint32) bool {
	return code >= 0x70 && code <= 0x87
}

func AvailableHoldKeys() []HoldKey {
	return []HoldKey{
		{ID: "rightAlt", Code: 0xA5, Name: "右 Alt"},
		{ID: "rightCtrl", Code: 0xA3, Name: "右 Ctrl"},
		{ID: "rightShift", Code: 0xA1, Name: "右 Shift"},
		{ID: "rightWin", Code: 0x5C, Name: "右 Win"},
		{ID: "leftAlt", Code: 0xA4, Name: "左 Alt"},
		{ID: "f13", Code: 0x7C, Name: "F13"},
	}
}
