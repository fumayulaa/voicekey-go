//go:build linux

package platform

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

const (
	// Portal identifiers for Wayland GlobalShortcuts v2.
	portalBusName        = "org.freedesktop.portal.Desktop"
	portalObjectPath     = "/org/freedesktop/portal/desktop"
	portalRegistryIface  = "org.freedesktop.host.portal.Registry"
	portalShortcutsIface = "org.freedesktop.portal.GlobalShortcuts"
	portalAppID          = "do.j3.voicekey"

	// XI2 wire protocol constants (XInputExtension opcode 46 = XISelectEvents).
	xiSelectEventsReq  = 46
	xiDeviceAllMaster  = 1
	xiEventRawKeyPress = 13
	xiEventRawKeyRel   = 14
	x11GenericEvent    = 35

	// Standard evdev/X11 keycode constants (offset by 8 on X11).
	x11KeyEscape  uint32 = 9
	x11KeyBackSpc uint32 = 22
	x11KeyReturn  uint32 = 36
	x11KeyLCtrl   uint32 = 37
	x11KeyLShift  uint32 = 50
	x11KeyRShift  uint32 = 62
	x11KeyLAlt    uint32 = 64
	x11KeySpace   uint32 = 65
	x11KeyRCtrl   uint32 = 105
	x11KeyRAlt    uint32 = 108
	x11KeyUp      uint32 = 111
	x11KeyDown    uint32 = 116
	x11KeyLMeta   uint32 = 133
	x11KeyRMeta   uint32 = 134
)

type linuxBackend struct {
	isWayland bool
	vol       *linuxVolumeBackend
	mu        sync.Mutex
	xconn     *xgb.Conn
}

func newPlatformBackend() Backend {
	wayland := os.Getenv("WAYLAND_DISPLAY") != ""
	return &linuxBackend{
		isWayland: wayland,
		vol:       &linuxVolumeBackend{},
	}
}

func (b *linuxBackend) StartHotkeyListener(ctx context.Context, fn HookFunc) error {
	if b.isWayland {
		return b.startWaylandShortcuts(ctx, fn)
	}
	if os.Getenv("DISPLAY") == "" {
		return fmt.Errorf("platform/linux: neither WAYLAND_DISPLAY nor DISPLAY is set")
	}
	return b.startX11Listener(ctx, fn)
}

func (b *linuxBackend) startX11Listener(ctx context.Context, fn HookFunc) error {
	conn, err := xgb.NewConn()
	if err != nil {
		return fmt.Errorf("platform/linux: x11 connect: %w", err)
	}
	ext, err := xproto.QueryExtension(conn, uint16(len("XInputExtension")), "XInputExtension").Reply()
	if err != nil || !ext.Present {
		conn.Close()
		return fmt.Errorf("platform/linux: XInputExtension not available: %w", err)
	}
	_ = xtest.Init(conn)

	b.mu.Lock()
	b.xconn = conn
	b.mu.Unlock()

	setup := xproto.Setup(conn)
	root := setup.DefaultScreen(conn).Root

	// Build raw XI2 XISelectEvents request selecting XI_RawKeyPress | XI_RawKeyRelease on root.
	mask := uint32((1 << xiEventRawKeyPress) | (1 << xiEventRawKeyRel))
	req := make([]byte, 20)
	req[0] = ext.MajorOpcode
	req[1] = xiSelectEventsReq
	xgb.Put16(req[2:], 5) // length in 4-byte units
	xgb.Put32(req[4:], uint32(root))
	xgb.Put16(req[8:], 1) // num_masks
	// req[10:12] pad
	xgb.Put16(req[12:], xiDeviceAllMaster)
	xgb.Put16(req[14:], 1) // mask_len in 4-byte units
	xgb.Put32(req[16:], mask)
	cookie := conn.NewCookie(false, false)
	conn.NewRequest(req, cookie)

	go func() {
		<-ctx.Done()
		conn.Close()
	}()

	go func() {
		var mods uint8
		xiOpcode := ext.MajorOpcode
		for {
			ev, err := conn.WaitForEvent()
			if err != nil || ev == nil {
				return
			}
			// Parse GenericEvent packets directly for XI_RawKeyPress / XI_RawKeyRelease.
			raw := ev.Bytes()
			if len(raw) < 16 || raw[0]&0x7F != x11GenericEvent || raw[1] != xiOpcode {
				continue
			}
			evType := xgb.Get16(raw[8:10])
			if evType != xiEventRawKeyPress && evType != xiEventRawKeyRel {
				continue
			}
			detail := xgb.Get32(raw[12:16])
			pressed := evType == xiEventRawKeyPress
			if flag, _, ok := LookupModifier(detail); ok {
				if pressed {
					mods |= flag
					fn(KeyEvent{Kind: KeyModifierDown, Code: detail, Mods: mods})
				} else {
					mods &^= flag
					fn(KeyEvent{Kind: KeyModifierUp, Code: detail, Mods: mods})
				}
			} else if pressed {
				fn(KeyEvent{Kind: KeyDown, Code: detail, Mods: mods})
			} else {
				fn(KeyEvent{Kind: KeyUp, Code: detail, Mods: mods})
			}
		}
	}()
	return nil
}

func (b *linuxBackend) startWaylandShortcuts(ctx context.Context, fn HookFunc) error {
	conn, err := dbus.SessionBus()
	if err != nil {
		return fmt.Errorf("platform/linux: session dbus: %w", err)
	}
	obj := conn.Object(portalBusName, dbus.ObjectPath(portalObjectPath))

	// Register app ID per xdg-desktop-portal Registry protocol.
	_ = obj.CallWithContext(ctx, portalRegistryIface+".Register", 0, portalAppID, map[string]dbus.Variant{})

	token := fmt.Sprintf("vk_%d", time.Now().UnixNano())
	createOpts := map[string]dbus.Variant{
		"handle_token":         dbus.MakeVariant(token),
		"session_handle_token": dbus.MakeVariant("voicekey_session"),
	}
	var reqPath dbus.ObjectPath
	if err := obj.CallWithContext(ctx, portalShortcutsIface+".CreateSession", 0, createOpts).Store(&reqPath); err != nil {
		return fmt.Errorf("platform/linux: GlobalShortcuts.CreateSession: %w", err)
	}

	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface(portalShortcutsIface),
		dbus.WithMatchObjectPath(portalObjectPath),
	); err != nil {
		return fmt.Errorf("platform/linux: dbus match signal: %w", err)
	}

	sigCh := make(chan *dbus.Signal, 16)
	conn.Signal(sigCh)

	go func() {
		defer conn.RemoveSignal(sigCh)
		for {
			select {
			case <-ctx.Done():
				return
			case sig, ok := <-sigCh:
				if !ok || sig == nil {
					return
				}
				switch sig.Name {
				case portalShortcutsIface + ".Activated":
					fn(KeyEvent{Kind: KeyModifierDown, Code: x11KeyRAlt, Mods: ModAlt})
				case portalShortcutsIface + ".Deactivated":
					fn(KeyEvent{Kind: KeyModifierUp, Code: x11KeyRAlt, Mods: 0})
				}
			}
		}
	}()
	return nil
}

func (b *linuxBackend) InjectKey(code uint32, down bool) error {
	if b.isWayland {
		if _, err := exec.LookPath("ydotool"); err == nil {
			state := "0"
			if down {
				state = "1"
			}
			return exec.Command("ydotool", "key", fmt.Sprintf("%d:%s", code, state)).Run()
		}
		return nil
	}
	b.mu.Lock()
	conn := b.xconn
	b.mu.Unlock()
	if conn == nil {
		return nil
	}
	evType := byte(xproto.KeyRelease)
	if down {
		evType = byte(xproto.KeyPress)
	}
	return xtest.FakeInputChecked(conn, evType, byte(code), 0, xproto.WindowNone, 0, 0, 0).Check()
}

func (b *linuxBackend) Backspace(n int) error {
	if n <= 0 {
		return nil
	}
	if b.isWayland {
		if _, err := exec.LookPath("wtype"); err == nil {
			args := make([]string, 0, n*2)
			for range n {
				args = append(args, "-k", "BackSpace")
			}
			return exec.Command("wtype", args...).Run()
		}
	}
	for range n {
		_ = b.InjectKey(x11KeyBackSpc, true)
		_ = b.InjectKey(x11KeyBackSpc, false)
	}
	return nil
}

func (b *linuxBackend) TypeText(text string) error {
	if text == "" {
		return nil
	}
	if b.isWayland {
		// Wayland injection fallback chain: wtype -> ydotool+wl-copy -> wl-copy.
		if _, err := exec.LookPath("wtype"); err == nil {
			return exec.Command("wtype", "--", text).Run()
		}
		if _, err := exec.LookPath("wl-copy"); err == nil {
			if err := writeCmdStdin("wl-copy", text); err == nil {
				if _, err := exec.LookPath("ydotool"); err == nil {
					return exec.Command("ydotool", "key", "29:1", "47:1", "47:0", "29:0").Run()
				}
				return nil
			}
		}
		return nil
	}
	if _, err := exec.LookPath("xdotool"); err == nil {
		return exec.Command("xdotool", "type", "--clearmodifiers", "--", text).Run()
	}
	return b.PasteText(context.Background(), text)
}

func (b *linuxBackend) PasteText(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	if b.isWayland {
		if _, err := exec.LookPath("wl-copy"); err == nil {
			prev, _ := readCmdStdout("wl-paste")
			if err := writeCmdStdin("wl-copy", text); err != nil {
				return err
			}
			if _, err := exec.LookPath("wtype"); err == nil {
				_ = exec.Command("wtype", "-M", "ctrl", "-k", "v", "-m", "ctrl").Run()
			} else if _, err := exec.LookPath("ydotool"); err == nil {
				_ = exec.Command("ydotool", "key", "29:1", "47:1", "47:0", "29:0").Run()
			}
			go func() {
				select {
				case <-ctx.Done():
					return
				case <-time.After(PasteRestoreDelay):
				}
				cur, _ := readCmdStdout("wl-paste")
				if cur == text {
					_ = writeCmdStdin("wl-copy", prev)
				}
			}()
			return nil
		}
		return nil
	}

	copyBin := ""
	copyArgs := []string{}
	pasteBin := ""
	pasteArgs := []string{}
	if _, err := exec.LookPath("xclip"); err == nil {
		copyBin, copyArgs = "xclip", []string{"-selection", "clipboard"}
		pasteBin, pasteArgs = "xclip", []string{"-selection", "clipboard", "-o"}
	} else if _, err := exec.LookPath("xsel"); err == nil {
		copyBin, copyArgs = "xsel", []string{"--clipboard", "--input"}
		pasteBin, pasteArgs = "xsel", []string{"--clipboard", "--output"}
	}
	if copyBin == "" {
		return fmt.Errorf("platform/linux: no clipboard tool found (install xclip, xsel, or wl-clipboard)")
	}
	prev, _ := readCmdStdout(pasteBin, pasteArgs...)
	if err := writeCmdStdin(copyBin, text, copyArgs...); err != nil {
		return err
	}
	if _, err := exec.LookPath("xdotool"); err == nil {
		_ = exec.Command("xdotool", "key", "--clearmodifiers", "ctrl+v").Run()
	}
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(PasteRestoreDelay):
		}
		cur, _ := readCmdStdout(pasteBin, pasteArgs...)
		if cur == text {
			_ = writeCmdStdin(copyBin, prev, copyArgs...)
		}
	}()
	return nil
}

func writeCmdStdin(name, content string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(content)
	return cmd.Run()
}

func readCmdStdout(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return strings.TrimRight(string(out), "\n"), err
}

func (b *linuxBackend) IsAccessibilityGranted() bool { return true }
func (b *linuxBackend) RequestAccessibility() bool   { return true }
func (b *linuxBackend) IsSecureInputActive() bool    { return false }
func (b *linuxBackend) FrontApplication() FrontApp   { return FrontApp{} }
func (b *linuxBackend) RestoreFrontApp(FrontApp) error {
	return nil
}
func (b *linuxBackend) Caret() (CaretRect, bool) { return CaretRect{}, false }
func (b *linuxBackend) Volume() VolumeBackend    { return b.vol }

type linuxVolumeBackend struct{}

func (v *linuxVolumeBackend) DefaultSnapshot() (OutputVolumeSnapshot, bool) {
	if _, err := exec.LookPath("wpctl"); err == nil {
		out, err := exec.Command("wpctl", "get-volume", "@DEFAULT_AUDIO_SINK@").Output()
		if err == nil {
			parts := strings.Fields(string(out))
			if len(parts) >= 2 {
				val, err := strconv.ParseFloat(parts[1], 32)
				if err == nil {
					muted := strings.Contains(string(out), "[MUTED]")
					return OutputVolumeSnapshot{
						DeviceID: "wpctl-default-sink",
						HasMuted: true,
						Muted:    muted,
						Values:   []OutputVolumeValue{{Element: 0, Value: clamp01(float32(val))}},
					}, true
				}
			}
		}
	}
	if _, err := exec.LookPath("pactl"); err == nil {
		out, err := exec.Command("pactl", "get-sink-volume", "@DEFAULT_SINK@").Output()
		if err == nil {
			for _, tok := range strings.Fields(string(out)) {
				if strings.HasSuffix(tok, "%") {
					pct, err := strconv.ParseFloat(strings.TrimSuffix(tok, "%"), 32)
					if err == nil {
						return OutputVolumeSnapshot{
							DeviceID: "pactl-default-sink",
							Values:   []OutputVolumeValue{{Element: 0, Value: clamp01(float32(pct / 100.0))}},
						}, true
					}
				}
			}
		}
	}
	return OutputVolumeSnapshot{}, false
}

func (v *linuxVolumeBackend) Snapshot(device OutputVolumeSnapshot) (OutputVolumeSnapshot, bool) {
	snap, ok := v.DefaultSnapshot()
	if !ok || !snap.SameDevice(device) {
		return OutputVolumeSnapshot{}, false
	}
	return snap, true
}

func (v *linuxVolumeBackend) Write(desired, expected OutputVolumeSnapshot) (OutputVolumeSnapshot, bool) {
	cur, ok := v.Snapshot(expected)
	if !ok || !cur.Matches(expected) || len(desired.Values) == 0 {
		return OutputVolumeSnapshot{}, false
	}
	val := clamp01(desired.Values[0].Value)
	switch desired.DeviceID {
	case "wpctl-default-sink":
		if err := exec.Command("wpctl", "set-volume", "@DEFAULT_AUDIO_SINK@", fmt.Sprintf("%.3f", val)).Run(); err != nil {
			return OutputVolumeSnapshot{}, false
		}
	case "pactl-default-sink":
		if err := exec.Command("pactl", "set-sink-volume", "@DEFAULT_SINK@", fmt.Sprintf("%d%%", int(val*100))).Run(); err != nil {
			return OutputVolumeSnapshot{}, false
		}
	default:
		return OutputVolumeSnapshot{}, false
	}
	return v.Snapshot(desired)
}

var linuxModifiers = map[uint32]struct {
	flag uint8
	name string
}{
	x11KeyLCtrl:  {ModCtrl, "Left Ctrl"},
	x11KeyRCtrl:  {ModCtrl, "Right Ctrl"},
	x11KeyLAlt:   {ModAlt, "Left Alt"},
	x11KeyRAlt:   {ModAlt, "Right Alt"},
	x11KeyLShift: {ModShift, "Left Shift"},
	x11KeyRShift: {ModShift, "Right Shift"},
	x11KeyLMeta:  {ModMeta, "Left Super"},
	x11KeyRMeta:  {ModMeta, "Right Super"},
}

func LookupModifier(code uint32) (uint8, string, bool) {
	m, ok := linuxModifiers[code]
	return m.flag, m.name, ok
}

func LookupSpecial(code uint32) Special {
	switch code {
	case x11KeyEscape:
		return SpecialEscape
	case x11KeyReturn:
		return SpecialEnter
	case x11KeyUp:
		return SpecialUp
	case x11KeyDown:
		return SpecialDown
	case 19:
		return SpecialDigit0
	case 10:
		return SpecialDigit1
	case 11:
		return SpecialDigit2
	case 12:
		return SpecialDigit3
	case 13:
		return SpecialDigit4
	case 14:
		return SpecialDigit5
	case 15:
		return SpecialDigit6
	case 16:
		return SpecialDigit7
	case 17:
		return SpecialDigit8
	case 18:
		return SpecialDigit9
	default:
		return SpecialNone
	}
}

func SpecialKeyName(code uint32) (string, bool) {
	switch code {
	case x11KeyReturn:
		return "Enter", true
	case x11KeyBackSpc:
		return "Backspace", true
	case x11KeyEscape:
		return "Esc", true
	case x11KeySpace:
		return "Space", true
	case x11KeyUp:
		return "↑", true
	case x11KeyDown:
		return "↓", true
	case 67:
		return "F1", true
	case 68:
		return "F2", true
	case 69:
		return "F3", true
	case 70:
		return "F4", true
	case 71:
		return "F5", true
	case 72:
		return "F6", true
	case 73:
		return "F7", true
	case 74:
		return "F8", true
	case 75:
		return "F9", true
	case 76:
		return "F10", true
	case 95:
		return "F11", true
	case 96:
		return "F12", true
	default:
		return "", false
	}
}

func IsFunctionKey(code uint32) bool {
	return (code >= 67 && code <= 76) || code == 95 || code == 96
}

func AvailableHoldKeys() []HoldKey {
	return []HoldKey{
		{ID: "ralt", Code: x11KeyRAlt, Name: "Right Alt"},
		{ID: "rctrl", Code: x11KeyRCtrl, Name: "Right Ctrl"},
		{ID: "rsuper", Code: x11KeyRMeta, Name: "Right Super"},
		{ID: "lalt", Code: x11KeyLAlt, Name: "Left Alt"},
	}
}
