//go:build darwin

package platform

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	cgEventKeyDown      uint32 = 10
	cgEventKeyUp        uint32 = 11
	cgEventFlagsChanged uint32 = 12

	cgEventTapDisabledByTimeout   uint32 = 0xFFFFFFFE
	cgEventTapDisabledByUserInput uint32 = 0xFFFFFFFF

	cgFieldAutorepeat uint32 = 8
	cgFieldKeycode    uint32 = 9
	cgFieldUserData   uint32 = 42

	cgFlagShift uint64 = 0x20000
	cgFlagCtrl  uint64 = 0x40000
	cgFlagAlt   uint64 = 0x80000
	cgFlagCmd   uint64 = 0x100000
	cgFlagFn    uint64 = 0x800000

	// Device-dependent modifier bits (IOKit/hidsystem/IOLLEvent.h) for side-specific release detection.
	nxDeviceLCtlMask   uint64 = 0x00000001
	nxDeviceLShiftMask uint64 = 0x00000002
	nxDeviceRShiftMask uint64 = 0x00000004
	nxDeviceLCmdMask   uint64 = 0x00000008
	nxDeviceRCmdMask   uint64 = 0x00000010
	nxDeviceLAltMask   uint64 = 0x00000020
	nxDeviceRAltMask   uint64 = 0x00000040
	nxDeviceRCtlMask   uint64 = 0x00002000

	cgSessionEventTap    uint32 = 1
	cgHeadInsertEventTap uint32 = 0
	cgTapOptionDefault   uint32 = 0
	cgEventSourceHID     int32  = 1

	macKeyReturn uint16 = 36
	macKeyDelete uint16 = 51
	macKeyEscape uint16 = 53
	macKeyV      uint16 = 9
	macKeyUp     uint16 = 126
	macKeyDown   uint16 = 125

	cfStringEncodingUTF8 uint32 = 0x08000100
	kAXValueCFRangeType  int32  = 4
	maxMacPasteboardSnap int    = 32 * 1024 * 1024

	// CoreAudio property selectors (FourCC big-endian).
	kAudioObjectSystemObject                  uint32 = 1
	kAudioHardwarePropertyDefaultOutputDevice uint32 = 0x644F7574 // 'dOut'
	kAudioDevicePropertyDeviceUID             uint32 = 0x75696420 // 'uid '
	kAudioDevicePropertyVolumeScalar          uint32 = 0x766F6C6D // 'volm'
	kAudioDevicePropertyMute                  uint32 = 0x6D757465 // 'mute'
	kAudioObjectPropertyScopeGlobal           uint32 = 0x676C6F62 // 'glob'
	kAudioObjectPropertyScopeOutput           uint32 = 0x6F757470 // 'outp'
	kAudioObjectPropertyElementMain           uint32 = 0
)

type audioObjectPropertyAddress struct {
	selector uint32
	scope    uint32
	element  uint32
}

type macCFRange struct {
	location int
	length   int
}

type macPasteboardRep struct {
	uti  string
	data []byte
}

type macPasteboardItemSnap struct {
	reps []macPasteboardRep
}

type darwinSymbols struct {
	once sync.Once
	err  error

	// CoreGraphics / ApplicationServices
	cgEventTapCreate                func(tap, place, options uint32, mask uint64, cb uintptr, refcon uintptr) uintptr
	cgEventTapEnable                func(tap uintptr, enable bool)
	cgEventGetIntegerValueField     func(event uintptr, field uint32) int64
	cgEventSetIntegerValueField     func(event uintptr, field uint32, val int64)
	cgEventGetFlags                 func(event uintptr) uint64
	cgEventSetFlags                 func(event uintptr, flags uint64)
	cgEventKeyboardGetUnicodeString func(event uintptr, maxLen uintptr, actual *uintptr, buf *uint16)
	cgEventKeyboardSetUnicodeString func(event uintptr, strLen uintptr, buf *uint16)
	cgEventCreateKeyboardEvent      func(source uintptr, keyCode uint16, keyDown bool) uintptr
	cgEventPost                     func(tap uint32, event uintptr)
	cgEventSourceCreate             func(stateID int32) uintptr

	// CoreFoundation
	cfMachPortCreateRunLoopSource func(alloc, port uintptr, order int) uintptr
	cfRunLoopGetCurrent           func() uintptr
	cfRunLoopAddSource            func(rl, src, mode uintptr)
	cfRunLoopRun                  func()
	cfRunLoopStop                 func(rl uintptr)
	cfRelease                     func(ref uintptr)
	cfHash                        func(ref uintptr) uintptr
	cfStringCreateWithCString     func(alloc uintptr, cStr string, encoding uint32) uintptr
	cfStringGetLength             func(str uintptr) int
	cfStringGetCString            func(str uintptr, buf *byte, bufSize int, encoding uint32) bool
	cfDataCreate                  func(alloc uintptr, bytes *byte, length int) uintptr
	cfDataGetLength               func(data uintptr) int
	cfDataGetBytePtr              func(data uintptr) uintptr
	kCFRunLoopCommonModes         uintptr

	// Accessibility / Carbon
	axIsProcessTrusted            func() bool
	axUIElementCreateSystemWide   func() uintptr
	axUIElementCopyAttributeValue func(elem uintptr, attr uintptr, value *uintptr) int32
	axValueGetValue               func(val uintptr, valType int32, outPtr unsafe.Pointer) bool
	isSecureEventInputEnabled     func() bool

	// ObjC runtime (AppKit NSPasteboard + NSWorkspace + NSRunningApplication)
	objcGetClass           func(name string) uintptr
	selRegisterName        func(name string) uintptr
	objcAutoreleasePoolPop func(pool uintptr)
	objcAutoreleasePoolPsh func() uintptr
	objcMsgSend            uintptr

	// CoreAudio
	audioObjectGetPropertyData    func(id uint32, addr *audioObjectPropertyAddress, qualSize uint32, qual unsafe.Pointer, dataSize *uint32, data unsafe.Pointer) int32
	audioObjectSetPropertyData    func(id uint32, addr *audioObjectPropertyAddress, qualSize uint32, qual unsafe.Pointer, dataSize uint32, data unsafe.Pointer) int32
	audioObjectHasProperty        func(id uint32, addr *audioObjectPropertyAddress) bool
	audioObjectIsPropertySettable func(id uint32, addr *audioObjectPropertyAddress, settable *bool) int32
}

var (
	macSym darwinSymbols

	darwinTapCallbackOnce sync.Once
	darwinTapCallbackPtr  uintptr
	darwinActiveTap       atomic.Uintptr
	darwinHookMu          sync.Mutex
	darwinActiveHook      HookFunc
)

func initDarwinTapCallback() {
	darwinTapCallbackOnce.Do(func() {
		darwinTapCallbackPtr = purego.NewCallback(darwinEventTapTrampoline)
	})
}

func darwinEventTapTrampoline(proxy uintptr, kind uint32, event uintptr, refcon uintptr) uintptr {
	if kind == cgEventTapDisabledByTimeout || kind == cgEventTapDisabledByUserInput {
		if tap := darwinActiveTap.Load(); tap != 0 {
			macSym.cgEventTapEnable(tap, true)
		}
		return event
	}
	if event == 0 {
		return event
	}
	if macSym.cgEventGetIntegerValueField(event, cgFieldUserData) == MagicUserData {
		return event
	}

	code := uint32(macSym.cgEventGetIntegerValueField(event, cgFieldKeycode))
	flags := macSym.cgEventGetFlags(event)
	mods := macModsFromFlags(flags)
	repeat := macSym.cgEventGetIntegerValueField(event, cgFieldAutorepeat) != 0

	var evKind KeyKind
	var chars string
	switch kind {
	case cgEventKeyDown:
		evKind = KeyDown
		var buf [8]uint16
		var actual uintptr
		macSym.cgEventKeyboardGetUnicodeString(event, uintptr(len(buf)), &actual, &buf[0])
		if actual > 0 {
			chars = utf16UnitsToString(buf[:actual])
		}
	case cgEventKeyUp:
		evKind = KeyUp
	case cgEventFlagsChanged:
		flag, _, ok := LookupModifier(code)
		if !ok {
			return event
		}
		if macModifierKeyPressed(code, flag, flags) {
			evKind = KeyModifierDown
		} else {
			evKind = KeyModifierUp
		}
	default:
		return event
	}

	darwinHookMu.Lock()
	fn := darwinActiveHook
	darwinHookMu.Unlock()
	if fn != nil && fn(KeyEvent{Kind: evKind, Code: code, Mods: mods, Repeat: repeat, Chars: chars}) {
		return 0
	}
	return event
}

func (s *darwinSymbols) load() error {
	s.once.Do(func() {
		appServices, err := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			s.err = fmt.Errorf("platform/darwin: dlopen ApplicationServices: %w", err)
			return
		}
		coreFoundation, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			s.err = fmt.Errorf("platform/darwin: dlopen CoreFoundation: %w", err)
			return
		}
		carbon, err := purego.Dlopen("/System/Library/Frameworks/Carbon.framework/Carbon", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			s.err = fmt.Errorf("platform/darwin: dlopen Carbon: %w", err)
			return
		}
		coreAudio, err := purego.Dlopen("/System/Library/Frameworks/CoreAudio.framework/CoreAudio", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			s.err = fmt.Errorf("platform/darwin: dlopen CoreAudio: %w", err)
			return
		}
		objc, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			s.err = fmt.Errorf("platform/darwin: dlopen libobjc: %w", err)
			return
		}
		_, _ = purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL)

		purego.RegisterLibFunc(&s.cgEventTapCreate, appServices, "CGEventTapCreate")
		purego.RegisterLibFunc(&s.cgEventTapEnable, appServices, "CGEventTapEnable")
		purego.RegisterLibFunc(&s.cgEventGetIntegerValueField, appServices, "CGEventGetIntegerValueField")
		purego.RegisterLibFunc(&s.cgEventSetIntegerValueField, appServices, "CGEventSetIntegerValueField")
		purego.RegisterLibFunc(&s.cgEventGetFlags, appServices, "CGEventGetFlags")
		purego.RegisterLibFunc(&s.cgEventSetFlags, appServices, "CGEventSetFlags")
		purego.RegisterLibFunc(&s.cgEventKeyboardGetUnicodeString, appServices, "CGEventKeyboardGetUnicodeString")
		purego.RegisterLibFunc(&s.cgEventKeyboardSetUnicodeString, appServices, "CGEventKeyboardSetUnicodeString")
		purego.RegisterLibFunc(&s.cgEventCreateKeyboardEvent, appServices, "CGEventCreateKeyboardEvent")
		purego.RegisterLibFunc(&s.cgEventPost, appServices, "CGEventPost")
		purego.RegisterLibFunc(&s.cgEventSourceCreate, appServices, "CGEventSourceCreate")
		purego.RegisterLibFunc(&s.axIsProcessTrusted, appServices, "AXIsProcessTrusted")
		purego.RegisterLibFunc(&s.axUIElementCreateSystemWide, appServices, "AXUIElementCreateSystemWide")
		purego.RegisterLibFunc(&s.axUIElementCopyAttributeValue, appServices, "AXUIElementCopyAttributeValue")
		purego.RegisterLibFunc(&s.axValueGetValue, appServices, "AXValueGetValue")

		purego.RegisterLibFunc(&s.cfMachPortCreateRunLoopSource, coreFoundation, "CFMachPortCreateRunLoopSource")
		purego.RegisterLibFunc(&s.cfRunLoopGetCurrent, coreFoundation, "CFRunLoopGetCurrent")
		purego.RegisterLibFunc(&s.cfRunLoopAddSource, coreFoundation, "CFRunLoopAddSource")
		purego.RegisterLibFunc(&s.cfRunLoopRun, coreFoundation, "CFRunLoopRun")
		purego.RegisterLibFunc(&s.cfRunLoopStop, coreFoundation, "CFRunLoopStop")
		purego.RegisterLibFunc(&s.cfRelease, coreFoundation, "CFRelease")
		purego.RegisterLibFunc(&s.cfHash, coreFoundation, "CFHash")
		purego.RegisterLibFunc(&s.cfStringCreateWithCString, coreFoundation, "CFStringCreateWithCString")
		purego.RegisterLibFunc(&s.cfStringGetLength, coreFoundation, "CFStringGetLength")
		purego.RegisterLibFunc(&s.cfStringGetCString, coreFoundation, "CFStringGetCString")
		purego.RegisterLibFunc(&s.cfDataCreate, coreFoundation, "CFDataCreate")
		purego.RegisterLibFunc(&s.cfDataGetLength, coreFoundation, "CFDataGetLength")
		purego.RegisterLibFunc(&s.cfDataGetBytePtr, coreFoundation, "CFDataGetBytePtr")
		if sym, err := purego.Dlsym(coreFoundation, "kCFRunLoopCommonModes"); err == nil && sym != 0 {
			s.kCFRunLoopCommonModes = *(*uintptr)(unsafe.Pointer(sym))
		}

		purego.RegisterLibFunc(&s.isSecureEventInputEnabled, carbon, "IsSecureEventInputEnabled")

		purego.RegisterLibFunc(&s.objcGetClass, objc, "objc_getClass")
		purego.RegisterLibFunc(&s.selRegisterName, objc, "sel_registerName")
		purego.RegisterLibFunc(&s.objcAutoreleasePoolPsh, objc, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&s.objcAutoreleasePoolPop, objc, "objc_autoreleasePoolPop")
		if sym, err := purego.Dlsym(objc, "objc_msgSend"); err == nil {
			s.objcMsgSend = sym
		}

		purego.RegisterLibFunc(&s.audioObjectGetPropertyData, coreAudio, "AudioObjectGetPropertyData")
		purego.RegisterLibFunc(&s.audioObjectSetPropertyData, coreAudio, "AudioObjectSetPropertyData")
		purego.RegisterLibFunc(&s.audioObjectHasProperty, coreAudio, "AudioObjectHasProperty")
		purego.RegisterLibFunc(&s.audioObjectIsPropertySettable, coreAudio, "AudioObjectIsPropertySettable")
	})
	return s.err
}

func macModsFromFlags(flags uint64) uint8 {
	var m uint8
	if flags&cgFlagCtrl != 0 {
		m |= ModCtrl
	}
	if flags&cgFlagAlt != 0 {
		m |= ModAlt
	}
	if flags&cgFlagShift != 0 {
		m |= ModShift
	}
	if flags&cgFlagCmd != 0 {
		m |= ModMeta
	}
	if flags&cgFlagFn != 0 {
		m |= ModFn
	}
	return m
}

func macFlagForMod(m uint8) uint64 {
	switch m {
	case ModCtrl:
		return cgFlagCtrl
	case ModAlt:
		return cgFlagAlt
	case ModShift:
		return cgFlagShift
	case ModMeta:
		return cgFlagCmd
	default:
		return cgFlagFn
	}
}

func macModifierKeyPressed(code uint32, flag uint8, flags uint64) bool {
	if flags&macFlagForMod(flag) == 0 {
		return false
	}
	var sideMask, pairMask uint64
	switch code {
	case 54:
		sideMask, pairMask = nxDeviceRCmdMask, nxDeviceLCmdMask|nxDeviceRCmdMask
	case 55:
		sideMask, pairMask = nxDeviceLCmdMask, nxDeviceLCmdMask|nxDeviceRCmdMask
	case 56:
		sideMask, pairMask = nxDeviceLShiftMask, nxDeviceLShiftMask|nxDeviceRShiftMask
	case 60:
		sideMask, pairMask = nxDeviceRShiftMask, nxDeviceLShiftMask|nxDeviceRShiftMask
	case 58:
		sideMask, pairMask = nxDeviceLAltMask, nxDeviceLAltMask|nxDeviceRAltMask
	case 61:
		sideMask, pairMask = nxDeviceRAltMask, nxDeviceLAltMask|nxDeviceRAltMask
	case 59:
		sideMask, pairMask = nxDeviceLCtlMask, nxDeviceLCtlMask|nxDeviceRCtlMask
	case 62:
		sideMask, pairMask = nxDeviceRCtlMask, nxDeviceLCtlMask|nxDeviceRCtlMask
	default:
		return true
	}
	if flags&pairMask != 0 {
		return flags&sideMask != 0
	}
	return true
}

func utf16UnitsToString(u []uint16) string {
	out := make([]rune, 0, len(u))
	for i := 0; i < len(u); i++ {
		r := rune(u[i])
		if r >= 0xD800 && r <= 0xDBFF && i+1 < len(u) && u[i+1] >= 0xDC00 && u[i+1] <= 0xDFFF {
			r = 0x10000 + ((r - 0xD800) << 10) + (rune(u[i+1]) - 0xDC00)
			i++
		}
		out = append(out, r)
	}
	return string(out)
}

type darwinBackend struct {
	mu        sync.Mutex
	runLoop   uintptr
	vol       *darwinVolumeBackend
	clipLease ClipboardLease[[]macPasteboardItemSnap]
	tapWakeCh chan struct{}
}

func newPlatformBackend() Backend {
	return &darwinBackend{vol: &darwinVolumeBackend{}, tapWakeCh: make(chan struct{}, 1)}
}

func (b *darwinBackend) StartHotkeyListener(ctx context.Context, fn HookFunc) error {
	if err := macSym.load(); err != nil {
		return err
	}
	initDarwinTapCallback()

	darwinHookMu.Lock()
	darwinActiveHook = fn
	darwinHookMu.Unlock()

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		mask := (uint64(1) << cgEventKeyDown) | (uint64(1) << cgEventKeyUp) | (uint64(1) << cgEventFlagsChanged)
		var tap uintptr
		attempts := 0
		for tap == 0 {
			if ctx.Err() != nil {
				return
			}
			tap = macSym.cgEventTapCreate(cgSessionEventTap, cgHeadInsertEventTap, cgTapOptionDefault, mask, darwinTapCallbackPtr, 0)
			if tap == 0 {
				attempts++
				wait := 2 * time.Second
				if attempts > 30 {
					wait = 10 * time.Second
				}
				select {
				case <-ctx.Done():
					return
				case <-b.tapWakeCh:
					attempts = 0
				case <-time.After(wait):
				}
			}
		}
		darwinActiveTap.Store(tap)
		defer func() {
			darwinActiveTap.Store(0)
			macSym.cfRelease(tap)
		}()

		src := macSym.cfMachPortCreateRunLoopSource(0, tap, 0)
		if src == 0 {
			return
		}
		defer macSym.cfRelease(src)

		rl := macSym.cfRunLoopGetCurrent()
		b.mu.Lock()
		b.runLoop = rl
		b.mu.Unlock()

		macSym.cfRunLoopAddSource(rl, src, macSym.kCFRunLoopCommonModes)
		macSym.cgEventTapEnable(tap, true)

		go func() {
			<-ctx.Done()
			b.mu.Lock()
			stopRL := b.runLoop
			b.mu.Unlock()
			if stopRL != 0 {
				macSym.cfRunLoopStop(stopRL)
			}
		}()

		macSym.cfRunLoopRun()
	}()
	return nil
}

func (b *darwinBackend) postKey(keyCode uint16, down bool, flags uint64) error {
	if !macSym.axIsProcessTrusted() {
		return errors.New("platform/darwin: Accessibility permission not granted for CGEventPost")
	}
	src := macSym.cgEventSourceCreate(cgEventSourceHID)
	if src != 0 {
		defer macSym.cfRelease(src)
	}
	ev := macSym.cgEventCreateKeyboardEvent(src, keyCode, down)
	if ev == 0 {
		return errors.New("platform/darwin: CGEventCreateKeyboardEvent returned nil")
	}
	defer macSym.cfRelease(ev)
	macSym.cgEventSetIntegerValueField(ev, cgFieldUserData, MagicUserData)
	if flags != 0 {
		macSym.cgEventSetFlags(ev, flags)
	}
	macSym.cgEventPost(cgSessionEventTap, ev)
	return nil
}

func (b *darwinBackend) InjectKey(code uint32, down bool) error {
	if err := macSym.load(); err != nil {
		return err
	}
	return b.postKey(uint16(code), down, 0)
}

func (b *darwinBackend) Backspace(n int) error {
	if n <= 0 {
		return nil
	}
	if err := macSym.load(); err != nil {
		return err
	}
	for range n {
		if err := b.postKey(macKeyDelete, true, 0); err != nil {
			return err
		}
		if err := b.postKey(macKeyDelete, false, 0); err != nil {
			return err
		}
	}
	return nil
}

func (b *darwinBackend) TypeText(text string) error {
	if text == "" {
		return nil
	}
	if err := macSym.load(); err != nil {
		return err
	}
	if !macSym.axIsProcessTrusted() {
		return errors.New("platform/darwin: Accessibility permission not granted for CGEventPost")
	}
	src := macSym.cgEventSourceCreate(cgEventSourceHID)
	if src != 0 {
		defer macSym.cfRelease(src)
	}
	for _, chunk := range SplitUTF16Chunks(text, MaxUTF16Chunk) {
		down := macSym.cgEventCreateKeyboardEvent(src, 0, true)
		up := macSym.cgEventCreateKeyboardEvent(src, 0, false)
		if down == 0 || up == 0 {
			if down != 0 {
				macSym.cfRelease(down)
			}
			if up != 0 {
				macSym.cfRelease(up)
			}
			return errors.New("platform/darwin: CGEventCreateKeyboardEvent returned nil")
		}
		macSym.cgEventSetIntegerValueField(down, cgFieldUserData, MagicUserData)
		macSym.cgEventKeyboardSetUnicodeString(down, uintptr(len(chunk)), &chunk[0])
		macSym.cgEventPost(cgSessionEventTap, down)
		macSym.cfRelease(down)

		macSym.cgEventSetIntegerValueField(up, cgFieldUserData, MagicUserData)
		macSym.cgEventKeyboardSetUnicodeString(up, uintptr(len(chunk)), &chunk[0])
		macSym.cgEventPost(cgSessionEventTap, up)
		macSym.cfRelease(up)
	}
	return nil
}

// withMacAutoreleasePool pins the current goroutine to its OS thread for the
// entire lifetime of an Objective-C autorelease pool. libobjc stores
// AutoreleasePoolPage::hotPage() in pthread TLS; popping a pool after the Go
// scheduler migrates the goroutine onto another OS thread dereferences a NULL
// page (+0x10) and terminates the process with SIGSEGV.
//
// Defer order is LIFO: UnlockOSThread is registered first so
// objc_autoreleasePoolPop always executes before the OS thread is unlocked,
// including on early returns and panics.
func withMacAutoreleasePool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := macSym.objcAutoreleasePoolPsh()
	defer macSym.objcAutoreleasePoolPop(pool)
	fn()
}

func (b *darwinBackend) PasteText(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	if err := macSym.load(); err != nil {
		return err
	}

	var (
		leaseGen   uint64
		afterWrite uint64
		pasteErr   error
	)
	withMacAutoreleasePool(func() {
		pb := macPasteboardGeneral()
		if pb == 0 {
			pasteErr = errors.New("platform/darwin: NSPasteboard generalPasteboard returned nil")
			return
		}

		var err error
		leaseGen, afterWrite, err = b.clipLease.ExecutePasteLocked(
			func(shouldSnapshot func(uint64) bool) ([]macPasteboardItemSnap, uint64, error) {
				needSnapshot := shouldSnapshot(uint64(macPasteboardChangeCount(pb)))
				var saved []macPasteboardItemSnap
				if needSnapshot {
					var serr error
					saved, serr = macPasteboardSnapshot(pb)
					if serr != nil {
						return nil, 0, serr
					}
				}
				ownedCount, werr := macPasteboardWriteString(pb, text)
				if werr != nil {
					return nil, 0, werr
				}
				return saved, ownedCount, nil
			},
		)
		if err != nil {
			pasteErr = err
			return
		}

		if kerr := errors.Join(
			b.postKey(macKeyV, true, cgFlagCmd),
			b.postKey(macKeyV, false, cgFlagCmd),
		); kerr != nil {
			_ = b.clipLease.CompleteRestore(leaseGen, afterWrite, func(expected uint64, orig []macPasteboardItemSnap) error {
				if uint64(macPasteboardChangeCount(pb)) != expected {
					return nil
				}
				return macPasteboardRestore(pb, orig)
			})
			pasteErr = kerr
			return
		}
	})
	if pasteErr != nil {
		return pasteErr
	}

	go func() {
		time.Sleep(PasteRestoreDelay)
		b.completeDelayedPasteRestore(leaseGen, afterWrite)
	}()
	return nil
}

func (b *darwinBackend) completeDelayedPasteRestore(leaseGen, afterWrite uint64) {
	_ = b.clipLease.CompleteRestore(leaseGen, afterWrite, func(expected uint64, orig []macPasteboardItemSnap) error {
		var rerr error
		withMacAutoreleasePool(func() {
			p := macPasteboardGeneral()
			if p == 0 || uint64(macPasteboardChangeCount(p)) != expected {
				return
			}
			rerr = macPasteboardRestore(p, orig)
		})
		return rerr
	})
}

func macObjcCall0(obj, sel uintptr) uintptr {
	r, _, _ := purego.SyscallN(macSym.objcMsgSend, obj, sel)
	return r
}

func macObjcCall1(obj, sel, a1 uintptr) uintptr {
	r, _, _ := purego.SyscallN(macSym.objcMsgSend, obj, sel, a1)
	return r
}

func macObjcCall2(obj, sel, a1, a2 uintptr) uintptr {
	r, _, _ := purego.SyscallN(macSym.objcMsgSend, obj, sel, a1, a2)
	return r
}

func macCFStringToGo(nsStr uintptr) string {
	if nsStr == 0 {
		return ""
	}
	length := macSym.cfStringGetLength(nsStr)
	if length <= 0 {
		return ""
	}
	buf := make([]byte, length*4+1)
	if !macSym.cfStringGetCString(nsStr, &buf[0], len(buf), cfStringEncodingUTF8) {
		return ""
	}
	for i, c := range buf {
		if c == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

func macPasteboardGeneral() uintptr {
	cls := macSym.objcGetClass("NSPasteboard")
	sel := macSym.selRegisterName("generalPasteboard")
	return macObjcCall0(cls, sel)
}

func macPasteboardChangeCount(pb uintptr) int {
	if pb == 0 {
		return 0
	}
	return int(macObjcCall0(pb, macSym.selRegisterName("changeCount")))
}

func macPasteboardSnapshot(pb uintptr) ([]macPasteboardItemSnap, error) {
	itemsArr := macObjcCall0(pb, macSym.selRegisterName("pasteboardItems"))
	if itemsArr == 0 {
		return nil, nil
	}
	selCount := macSym.selRegisterName("count")
	selObjAt := macSym.selRegisterName("objectAtIndex:")
	selTypes := macSym.selRegisterName("types")
	selDataForType := macSym.selRegisterName("dataForType:")

	itemCount := int(macObjcCall0(itemsArr, selCount))
	if itemCount == 0 {
		return nil, nil
	}

	out := make([]macPasteboardItemSnap, 0, itemCount)
	totalBytes := 0
	for i := 0; i < itemCount; i++ {
		item := macObjcCall1(itemsArr, selObjAt, uintptr(i))
		if item == 0 {
			continue
		}
		typesArr := macObjcCall0(item, selTypes)
		if typesArr == 0 {
			continue
		}
		tCount := int(macObjcCall0(typesArr, selCount))
		var snapItem macPasteboardItemSnap
		for j := 0; j < tCount; j++ {
			nsUTI := macObjcCall1(typesArr, selObjAt, uintptr(j))
			uti := macCFStringToGo(nsUTI)
			if uti == "" {
				continue
			}
			nsData := macObjcCall1(item, selDataForType, nsUTI)
			if nsData == 0 {
				return nil, ErrClipboardRichContentPreserved
			}
			dLen := macSym.cfDataGetLength(nsData)
			if dLen < 0 || totalBytes+dLen > maxMacPasteboardSnap {
				return nil, ErrClipboardRichContentPreserved
			}
			var raw []byte
			if dLen > 0 {
				ptr := macSym.cfDataGetBytePtr(nsData)
				if ptr == 0 {
					return nil, ErrClipboardRichContentPreserved
				}
				raw = make([]byte, dLen)
				copy(raw, unsafe.Slice((*byte)(unsafe.Pointer(ptr)), dLen))
				totalBytes += dLen
			}
			snapItem.reps = append(snapItem.reps, macPasteboardRep{uti: uti, data: raw})
		}
		if len(snapItem.reps) > 0 {
			out = append(out, snapItem)
		}
	}
	return out, nil
}

func macPasteboardRestore(pb uintptr, items []macPasteboardItemSnap) error {
	if pb == 0 {
		return errors.New("platform/darwin: nil pasteboard")
	}
	macObjcCall0(pb, macSym.selRegisterName("clearContents"))
	if len(items) == 0 {
		return nil
	}
	mutArrCls := macSym.objcGetClass("NSMutableArray")
	itemCls := macSym.objcGetClass("NSPasteboardItem")
	selArrayWithCap := macSym.selRegisterName("arrayWithCapacity:")
	selAddObj := macSym.selRegisterName("addObject:")
	selAlloc := macSym.selRegisterName("alloc")
	selInit := macSym.selRegisterName("init")
	selRelease := macSym.selRegisterName("release")
	selSetData := macSym.selRegisterName("setData:forType:")
	selWriteObjects := macSym.selRegisterName("writeObjects:")

	arr := macObjcCall1(mutArrCls, selArrayWithCap, uintptr(len(items)))
	if arr == 0 {
		return errors.New("platform/darwin: NSMutableArray allocation failed")
	}
	for _, snapItem := range items {
		pbItem := macObjcCall0(macObjcCall0(itemCls, selAlloc), selInit)
		if pbItem == 0 {
			continue
		}
		for _, rep := range snapItem.reps {
			nsUTI := macSym.cfStringCreateWithCString(0, rep.uti, cfStringEncodingUTF8)
			if nsUTI == 0 {
				continue
			}
			var bPtr *byte
			if len(rep.data) > 0 {
				bPtr = &rep.data[0]
			}
			cfData := macSym.cfDataCreate(0, bPtr, len(rep.data))
			if cfData != 0 {
				macObjcCall2(pbItem, selSetData, cfData, nsUTI)
				macSym.cfRelease(cfData)
			}
			macSym.cfRelease(nsUTI)
		}
		macObjcCall1(arr, selAddObj, pbItem)
		macObjcCall0(pbItem, selRelease)
	}
	if macObjcCall1(pb, selWriteObjects, arr) == 0 {
		return errors.New("platform/darwin: NSPasteboard writeObjects failed")
	}
	return nil
}

func macPasteboardWriteString(pb uintptr, text string) (uint64, error) {
	if pb == 0 {
		return 0, errors.New("platform/darwin: nil pasteboard")
	}
	ownedCount := uint64(macObjcCall0(pb, macSym.selRegisterName("clearContents")))
	if text == "" {
		return ownedCount, nil
	}
	nsType := macSym.cfStringCreateWithCString(0, "public.utf8-plain-text", cfStringEncodingUTF8)
	if nsType == 0 {
		return 0, errors.New("platform/darwin: CFString UTI allocation failed")
	}
	defer macSym.cfRelease(nsType)
	nsStr := macSym.cfStringCreateWithCString(0, text, cfStringEncodingUTF8)
	if nsStr == 0 {
		return 0, errors.New("platform/darwin: CFString payload allocation failed")
	}
	defer macSym.cfRelease(nsStr)
	if macObjcCall2(pb, macSym.selRegisterName("setString:forType:"), nsStr, nsType) == 0 {
		return 0, errors.New("platform/darwin: NSPasteboard setString:forType: failed")
	}
	return ownedCount, nil
}

func (b *darwinBackend) IsAccessibilityGranted() bool {
	if err := macSym.load(); err != nil {
		return false
	}
	return macSym.axIsProcessTrusted()
}

func (b *darwinBackend) RequestAccessibility() bool {
	select {
	case b.tapWakeCh <- struct{}{}:
	default:
	}
	if b.IsAccessibilityGranted() {
		return true
	}
	_ = exec.Command("open", "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility").Start()
	return b.IsAccessibilityGranted()
}

func (b *darwinBackend) IsSecureInputActive() bool {
	if err := macSym.load(); err != nil {
		return false
	}
	return macSym.isSecureEventInputEnabled()
}

func (b *darwinBackend) FrontApplication() FrontApp {
	if err := macSym.load(); err != nil {
		return FrontApp{}
	}
	var out FrontApp
	withMacAutoreleasePool(func() {
		wsCls := macSym.objcGetClass("NSWorkspace")
		if wsCls == 0 {
			return
		}
		ws := macObjcCall0(wsCls, macSym.selRegisterName("sharedWorkspace"))
		if ws == 0 {
			return
		}
		app := macObjcCall0(ws, macSym.selRegisterName("frontmostApplication"))
		if app == 0 {
			return
		}
		pid := int(int32(macObjcCall0(app, macSym.selRegisterName("processIdentifier"))))
		bundleID := macCFStringToGo(macObjcCall0(app, macSym.selRegisterName("bundleIdentifier")))
		name := macCFStringToGo(macObjcCall0(app, macSym.selRegisterName("localizedName")))

		out = FrontApp{
			Name:     name,
			BundleID: bundleID,
			PID:      pid,
		}

		// Query Accessibility focused UI element and selected text range so intra-window
		// field switches or cursor moves are detected reliably before destructive backspaces.
		if macSym.axIsProcessTrusted() && macSym.axUIElementCreateSystemWide != nil {
			sysElem := macSym.axUIElementCreateSystemWide()
			if sysElem != 0 {
				defer macSym.cfRelease(sysElem)
				attrFocus := macSym.cfStringCreateWithCString(0, "AXFocusedUIElement", cfStringEncodingUTF8)
				if attrFocus != 0 {
					defer macSym.cfRelease(attrFocus)
					var focusedElem uintptr
					if macSym.axUIElementCopyAttributeValue(sysElem, attrFocus, &focusedElem) == 0 && focusedElem != 0 {
						defer macSym.cfRelease(focusedElem)
						out.FocusHandle = macSym.cfHash(focusedElem)
						attrRange := macSym.cfStringCreateWithCString(0, "AXSelectedTextRange", cfStringEncodingUTF8)
						if attrRange != 0 {
							defer macSym.cfRelease(attrRange)
							var rangeVal uintptr
							if macSym.axUIElementCopyAttributeValue(focusedElem, attrRange, &rangeVal) == 0 && rangeVal != 0 {
								defer macSym.cfRelease(rangeVal)
								var cfr macCFRange
								if macSym.axValueGetValue(rangeVal, kAXValueCFRangeType, unsafe.Pointer(&cfr)) && cfr.location >= 0 && cfr.length >= 0 {
									out.CaretStart = cfr.location
									out.CaretEnd = cfr.location + cfr.length
									out.HasCaret = true
								}
							}
						}
					}
				}
			}
		}
	})
	return out
}

func (b *darwinBackend) RestoreFrontApp(app FrontApp) error {
	if app.PID <= 0 {
		return nil
	}
	if err := macSym.load(); err != nil {
		return err
	}
	withMacAutoreleasePool(func() {
		cls := macSym.objcGetClass("NSRunningApplication")
		if cls == 0 {
			return
		}
		runApp := macObjcCall1(cls, macSym.selRegisterName("runningApplicationWithProcessIdentifier:"), uintptr(int32(app.PID)))
		if runApp == 0 {
			return
		}
		macObjcCall1(runApp, macSym.selRegisterName("activateWithOptions:"), 2)
	})
	return nil
}

func (b *darwinBackend) Caret() (CaretRect, bool) {
	return CaretRect{}, false
}

func (b *darwinBackend) Volume() VolumeBackend {
	return b.vol
}

type darwinVolumeBackend struct{}

func (v *darwinVolumeBackend) DefaultSnapshot() (OutputVolumeSnapshot, bool) {
	if err := macSym.load(); err != nil {
		return OutputVolumeSnapshot{}, false
	}
	addr := audioObjectPropertyAddress{
		selector: kAudioHardwarePropertyDefaultOutputDevice,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	var devID uint32
	size := uint32(unsafe.Sizeof(devID))
	if macSym.audioObjectGetPropertyData(kAudioObjectSystemObject, &addr, 0, nil, &size, unsafe.Pointer(&devID)) != 0 || devID == 0 {
		return OutputVolumeSnapshot{}, false
	}
	return v.snapshotDeviceID(devID)
}

func (v *darwinVolumeBackend) Snapshot(device OutputVolumeSnapshot) (OutputVolumeSnapshot, bool) {
	if err := macSym.load(); err != nil || device.NativeID == 0 {
		return OutputVolumeSnapshot{}, false
	}
	snap, ok := v.snapshotDeviceID(uint32(device.NativeID))
	if !ok || !snap.SameDevice(device) {
		return OutputVolumeSnapshot{}, false
	}
	return snap, true
}

func (v *darwinVolumeBackend) snapshotDeviceID(devID uint32) (OutputVolumeSnapshot, bool) {
	uidAddr := audioObjectPropertyAddress{
		selector: kAudioDevicePropertyDeviceUID,
		scope:    kAudioObjectPropertyScopeGlobal,
		element:  kAudioObjectPropertyElementMain,
	}
	var uidRef uintptr
	uidSize := uint32(unsafe.Sizeof(uidRef))
	if macSym.audioObjectGetPropertyData(devID, &uidAddr, 0, nil, &uidSize, unsafe.Pointer(&uidRef)) != 0 || uidRef == 0 {
		return OutputVolumeSnapshot{}, false
	}
	defer macSym.cfRelease(uidRef)
	var buf [256]byte
	if !macSym.cfStringGetCString(uidRef, &buf[0], len(buf), cfStringEncodingUTF8) {
		return OutputVolumeSnapshot{}, false
	}
	uid := ""
	for i, c := range buf {
		if c == 0 {
			uid = string(buf[:i])
			break
		}
	}

	snap := OutputVolumeSnapshot{
		DeviceID: uid,
		NativeID: uint64(devID),
	}

	muteAddr := audioObjectPropertyAddress{
		selector: kAudioDevicePropertyMute,
		scope:    kAudioObjectPropertyScopeOutput,
		element:  kAudioObjectPropertyElementMain,
	}
	if macSym.audioObjectHasProperty(devID, &muteAddr) {
		var muted uint32
		mSize := uint32(unsafe.Sizeof(muted))
		if macSym.audioObjectGetPropertyData(devID, &muteAddr, 0, nil, &mSize, unsafe.Pointer(&muted)) == 0 {
			snap.HasMuted = true
			snap.Muted = muted != 0
		}
	}

	volAddr := audioObjectPropertyAddress{
		selector: kAudioDevicePropertyVolumeScalar,
		scope:    kAudioObjectPropertyScopeOutput,
		element:  kAudioObjectPropertyElementMain,
	}
	if macSym.audioObjectHasProperty(devID, &volAddr) {
		var val float32
		vSize := uint32(unsafe.Sizeof(val))
		if macSym.audioObjectGetPropertyData(devID, &volAddr, 0, nil, &vSize, unsafe.Pointer(&val)) == 0 {
			snap.Values = []OutputVolumeValue{{Element: 0, Value: val}}
		}
	} else {
		for ch := uint32(1); ch <= 2; ch++ {
			chAddr := audioObjectPropertyAddress{
				selector: kAudioDevicePropertyVolumeScalar,
				scope:    kAudioObjectPropertyScopeOutput,
				element:  ch,
			}
			if !macSym.audioObjectHasProperty(devID, &chAddr) {
				continue
			}
			var val float32
			vSize := uint32(unsafe.Sizeof(val))
			if macSym.audioObjectGetPropertyData(devID, &chAddr, 0, nil, &vSize, unsafe.Pointer(&val)) == 0 {
				snap.Values = append(snap.Values, OutputVolumeValue{Element: ch, Value: val})
			}
		}
	}
	if len(snap.Values) == 0 {
		return OutputVolumeSnapshot{}, false
	}
	return snap, true
}

func (v *darwinVolumeBackend) Write(desired, expected OutputVolumeSnapshot) (OutputVolumeSnapshot, bool) {
	cur, ok := v.Snapshot(expected)
	if !ok || !cur.Matches(expected) {
		return OutputVolumeSnapshot{}, false
	}
	devID := uint32(desired.NativeID)
	for _, entry := range desired.Values {
		addr := audioObjectPropertyAddress{
			selector: kAudioDevicePropertyVolumeScalar,
			scope:    kAudioObjectPropertyScopeOutput,
			element:  entry.Element,
		}
		var settable bool
		if macSym.audioObjectIsPropertySettable(devID, &addr, &settable) != 0 || !settable {
			return OutputVolumeSnapshot{}, false
		}
		val := clamp01(entry.Value)
		if macSym.audioObjectSetPropertyData(devID, &addr, 0, nil, uint32(unsafe.Sizeof(val)), unsafe.Pointer(&val)) != 0 {
			return OutputVolumeSnapshot{}, false
		}
	}
	return v.Snapshot(desired)
}

var macModifiers = map[uint32]struct {
	flag uint8
	name string
}{
	54: {ModMeta, "⌘ Right"},
	55: {ModMeta, "⌘ Left"},
	56: {ModShift, "⇧ Left"},
	58: {ModAlt, "⌥ Left"},
	59: {ModCtrl, "⌃ Left"},
	60: {ModShift, "⇧ Right"},
	61: {ModAlt, "⌥ Right"},
	62: {ModCtrl, "⌃ Right"},
	63: {ModFn, "Fn"},
}

func LookupModifier(code uint32) (uint8, string, bool) {
	m, ok := macModifiers[code]
	return m.flag, m.name, ok
}

func LookupSpecial(code uint32) Special {
	switch code {
	case uint32(macKeyEscape):
		return SpecialEscape
	case uint32(macKeyReturn), 76:
		return SpecialEnter
	case uint32(macKeyUp):
		return SpecialUp
	case uint32(macKeyDown):
		return SpecialDown
	case 48:
		return SpecialTab
	case 29, 82:
		return SpecialDigit0
	case 18, 83:
		return SpecialDigit1
	case 19, 84:
		return SpecialDigit2
	case 20, 85:
		return SpecialDigit3
	case 21, 86:
		return SpecialDigit4
	case 23, 87:
		return SpecialDigit5
	case 22, 88:
		return SpecialDigit6
	case 26, 89:
		return SpecialDigit7
	case 28, 91:
		return SpecialDigit8
	case 25, 92:
		return SpecialDigit9
	default:
		return SpecialNone
	}
}

// IsNavigationKey reports whether code moves the text caret or switches focused fields.
func IsNavigationKey(code uint32) bool {
	switch code {
	case 48, 51, 115, 116, 117, 119, 121, 123, 124, 125, 126:
		return true
	default:
		return false
	}
}

func SpecialKeyName(code uint32) (string, bool) {
	switch code {
	case 36:
		return "Return", true
	case 48:
		return "Tab", true
	case 49:
		return "Space", true
	case 51:
		return "Delete", true
	case 53:
		return "Esc", true
	case 125:
		return "↓", true
	case 126:
		return "↑", true
	case 122:
		return "F1", true
	case 120:
		return "F2", true
	case 99:
		return "F3", true
	case 118:
		return "F4", true
	case 96:
		return "F5", true
	case 97:
		return "F6", true
	case 98:
		return "F7", true
	case 100:
		return "F8", true
	case 101:
		return "F9", true
	case 109:
		return "F10", true
	case 103:
		return "F11", true
	case 111:
		return "F12", true
	default:
		return "", false
	}
}

func IsFunctionKey(code uint32) bool {
	switch code {
	case 122, 120, 99, 118, 96, 97, 98, 100, 101, 109, 103, 111, 105, 107, 113, 106, 64, 79, 80, 90:
		return true
	default:
		return false
	}
}

func AvailableHoldKeys() []HoldKey {
	return []HoldKey{
		{ID: "fn", Code: 63, Name: "Fn / Globe"},
		{ID: "ralt", Code: 61, Name: "Right Option (⌥)"},
		{ID: "rcmd", Code: 54, Name: "Right Command (⌘)"},
		{ID: "rctrl", Code: 62, Name: "Right Control (⌃)"},
		{ID: "lalt", Code: 58, Name: "Left Option (⌥)"},
	}
}

// IsHotkeyHookActive reports whether the macOS CGEventTap is currently active.
func IsHotkeyHookActive() bool {
	return darwinActiveTap.Load() != 0
}

// IsProcessElevated reports false on macOS (Windows UIPI concept does not apply).
func IsProcessElevated() bool { return false }
