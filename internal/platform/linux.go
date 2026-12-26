//go:build linux

package platform

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	portalRequestIface   = "org.freedesktop.portal.Request"
	portalSessionIface   = "org.freedesktop.portal.Session"
	portalAppID          = "do.j3.voicekey"

	portalShortcutHoldID = "voicekey-hold"
	portalShortcutTapID  = "voicekey-tap"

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

// PortalShortcutSpec matches xdg-desktop-portal GlobalShortcuts.BindShortcuts `a(sa{sv})` element.
type PortalShortcutSpec struct {
	ID      string
	Options map[string]dbus.Variant
}

type linuxBackend struct {
	isWayland bool
	vol       *linuxVolumeBackend
	clipLease ClipboardLease[string]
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
	linuxHookActive.Store(true)
	go func() { <-ctx.Done(); linuxHookActive.Store(false) }()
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

	mask := uint32((1 << xiEventRawKeyPress) | (1 << xiEventRawKeyRel))
	req := make([]byte, 20)
	req[0] = ext.MajorOpcode
	req[1] = xiSelectEventsReq
	xgb.Put16(req[2:], 5)
	xgb.Put32(req[4:], uint32(root))
	xgb.Put16(req[8:], 1)
	xgb.Put16(req[12:], xiDeviceAllMaster)
	xgb.Put16(req[14:], 1)
	xgb.Put32(req[16:], mask)
	cookie := conn.NewCookie(false, false)
	conn.NewRequest(req, cookie)

	go func() {
		<-ctx.Done()
		b.mu.Lock()
		if b.xconn == conn {
			b.xconn = nil
		}
		b.mu.Unlock()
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

func portalExpectedRequestPath(senderName, token string) dbus.ObjectPath {
	sanitized := strings.TrimPrefix(senderName, ":")
	sanitized = strings.ReplaceAll(sanitized, ".", "_")
	return dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/portal/desktop/request/%s/%s", sanitized, token))
}

func parsePortalSessionHandle(results map[string]dbus.Variant) (dbus.ObjectPath, error) {
	v, ok := results["session_handle"]
	if !ok {
		return "", errors.New("platform/linux: portal CreateSession response missing session_handle")
	}
	switch val := v.Value().(type) {
	case dbus.ObjectPath:
		if val == "" || !val.IsValid() {
			return "", errors.New("platform/linux: invalid empty portal session_handle")
		}
		return val, nil
	case string:
		p := dbus.ObjectPath(val)
		if p == "" || !p.IsValid() {
			return "", errors.New("platform/linux: invalid string portal session_handle")
		}
		return p, nil
	default:
		return "", fmt.Errorf("platform/linux: unexpected session_handle type %T", v.Value())
	}
}

func parsePortalBoundShortcuts(results map[string]dbus.Variant) ([]string, error) {
	v, ok := results["shortcuts"]
	if !ok {
		return nil, errors.New("platform/linux: portal BindShortcuts response missing shortcuts list")
	}
	var ids []string
	switch list := v.Value().(type) {
	case []PortalShortcutSpec:
		for _, item := range list {
			if item.ID != "" {
				ids = append(ids, item.ID)
			}
		}
	case [][]any:
		for _, tuple := range list {
			if len(tuple) > 0 {
				if id, ok := tuple[0].(string); ok && id != "" {
					ids = append(ids, id)
				}
			}
		}
	default:
		return nil, fmt.Errorf("platform/linux: unexpected shortcuts payload type %T", v.Value())
	}
	if len(ids) == 0 {
		return nil, errors.New("platform/linux: portal BindShortcuts bound zero shortcuts")
	}
	return ids, nil
}

func portalEventForSignal(memberName, shortcutID string) (KeyEvent, bool) {
	switch shortcutID {
	case portalShortcutHoldID:
		switch memberName {
		case portalShortcutsIface + ".Activated":
			return KeyEvent{Kind: KeyPortalHoldDown}, true
		case portalShortcutsIface + ".Deactivated":
			return KeyEvent{Kind: KeyPortalHoldUp}, true
		}
	case portalShortcutTapID:
		if memberName == portalShortcutsIface+".Activated" {
			return KeyEvent{Kind: KeyPortalTap}, true
		}
	}
	return KeyEvent{}, false
}

func callPortalRequest(
	ctx context.Context,
	conn *dbus.Conn,
	token string,
	timeout time.Duration,
	invoke func() (dbus.ObjectPath, error),
) (map[string]dbus.Variant, error) {
	names := conn.Names()
	if len(names) == 0 {
		return nil, errors.New("platform/linux: dbus connection has no unique sender name")
	}
	expectedPath := portalExpectedRequestPath(names[0], token)

	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface(portalRequestIface),
		dbus.WithMatchMember("Response"),
	); err != nil {
		return nil, fmt.Errorf("platform/linux: add Request.Response match: %w", err)
	}
	defer func() {
		_ = conn.RemoveMatchSignal(
			dbus.WithMatchInterface(portalRequestIface),
			dbus.WithMatchMember("Response"),
		)
	}()

	sigCh := make(chan *dbus.Signal, 16)
	conn.Signal(sigCh)
	defer conn.RemoveSignal(sigCh)

	actualPath, err := invoke()
	if err != nil {
		return nil, err
	}
	if actualPath != "" {
		expectedPath = actualPath
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		select {
		case <-reqCtx.Done():
			return nil, fmt.Errorf("platform/linux: portal request %s timed out: %w", expectedPath, reqCtx.Err())
		case sig, ok := <-sigCh:
			if !ok || sig == nil {
				return nil, errors.New("platform/linux: dbus signal channel closed")
			}
			if sig.Name != portalRequestIface+".Response" || sig.Path != expectedPath {
				continue
			}
			if len(sig.Body) < 2 {
				return nil, errors.New("platform/linux: malformed portal Request.Response body")
			}
			code, ok := sig.Body[0].(uint32)
			if !ok {
				return nil, fmt.Errorf("platform/linux: unexpected portal response code type %T", sig.Body[0])
			}
			if code != 0 {
				return nil, fmt.Errorf("platform/linux: portal request rejected or cancelled (code=%d)", code)
			}
			results, ok := sig.Body[1].(map[string]dbus.Variant)
			if !ok {
				return nil, fmt.Errorf("platform/linux: unexpected portal results type %T", sig.Body[1])
			}
			return results, nil
		}
	}
}

func defaultWaylandShortcutsSpec() []PortalShortcutSpec {
	return []PortalShortcutSpec{
		{
			ID: portalShortcutHoldID,
			Options: map[string]dbus.Variant{
				"description":       dbus.MakeVariant("VoiceKey 按住说话 (Hold to Talk)"),
				"preferred_trigger": dbus.MakeVariant("ALT+grave"),
			},
		},
		{
			ID: portalShortcutTapID,
			Options: map[string]dbus.Variant{
				"description":       dbus.MakeVariant("VoiceKey 点按开关听写 (Toggle Dictation)"),
				"preferred_trigger": dbus.MakeVariant("CTRL+SHIFT+space"),
			},
		},
	}
}

func (b *linuxBackend) startWaylandShortcuts(ctx context.Context, fn HookFunc) error {
	conn, err := dbus.SessionBus()
	if err != nil {
		return fmt.Errorf("platform/linux: session dbus: %w", err)
	}
	obj := conn.Object(portalBusName, dbus.ObjectPath(portalObjectPath))

	_ = obj.CallWithContext(ctx, portalRegistryIface+".Register", 0, portalAppID, map[string]dbus.Variant{}).Err

	createTok := fmt.Sprintf("vk_create_%d", time.Now().UnixNano())
	createResults, err := callPortalRequest(ctx, conn, createTok, 10*time.Second, func() (dbus.ObjectPath, error) {
		createOpts := map[string]dbus.Variant{
			"handle_token":         dbus.MakeVariant(createTok),
			"session_handle_token": dbus.MakeVariant(fmt.Sprintf("vk_sess_%d", time.Now().UnixNano())),
		}
		var reqPath dbus.ObjectPath
		if err := obj.CallWithContext(ctx, portalShortcutsIface+".CreateSession", 0, createOpts).Store(&reqPath); err != nil {
			return "", fmt.Errorf("platform/linux: GlobalShortcuts.CreateSession: %w", err)
		}
		return reqPath, nil
	})
	if err != nil {
		return err
	}
	sessionHandle, err := parsePortalSessionHandle(createResults)
	if err != nil {
		return err
	}

	bindTok := fmt.Sprintf("vk_bind_%d", time.Now().UnixNano())
	shortcutsSpec := defaultWaylandShortcutsSpec()
	bindResults, err := callPortalRequest(ctx, conn, bindTok, 30*time.Second, func() (dbus.ObjectPath, error) {
		bindOpts := map[string]dbus.Variant{
			"handle_token": dbus.MakeVariant(bindTok),
		}
		var reqPath dbus.ObjectPath
		if err := obj.CallWithContext(ctx, portalShortcutsIface+".BindShortcuts", 0, sessionHandle, shortcutsSpec, "", bindOpts).Store(&reqPath); err != nil {
			return "", fmt.Errorf("platform/linux: GlobalShortcuts.BindShortcuts: %w", err)
		}
		return reqPath, nil
	})
	if err != nil {
		_ = conn.Object(portalBusName, sessionHandle).Call(portalSessionIface+".Close", 0).Err
		return err
	}
	boundIDs, err := parsePortalBoundShortcuts(bindResults)
	if err != nil {
		_ = conn.Object(portalBusName, sessionHandle).Call(portalSessionIface+".Close", 0).Err
		return err
	}
	allowedIDs := make(map[string]bool, len(boundIDs))
	for _, id := range boundIDs {
		allowedIDs[id] = true
	}

	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface(portalShortcutsIface),
		dbus.WithMatchObjectPath(portalObjectPath),
	); err != nil {
		_ = conn.Object(portalBusName, sessionHandle).Call(portalSessionIface+".Close", 0).Err
		return fmt.Errorf("platform/linux: dbus match signal: %w", err)
	}

	sigCh := make(chan *dbus.Signal, 16)
	conn.Signal(sigCh)

	go func() {
		defer func() {
			conn.RemoveSignal(sigCh)
			_ = conn.Object(portalBusName, sessionHandle).Call(portalSessionIface+".Close", 0).Err
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case sig, ok := <-sigCh:
				if !ok || sig == nil || len(sig.Body) < 2 {
					if !ok {
						return
					}
					continue
				}
				sigSess, ok1 := sig.Body[0].(dbus.ObjectPath)
				shortcutID, ok2 := sig.Body[1].(string)
				if !ok1 || !ok2 || sigSess != sessionHandle || !allowedIDs[shortcutID] {
					continue
				}
				if ev, ok := portalEventForSignal(sig.Name, shortcutID); ok {
					fn(ev)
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
		return errors.New("platform/linux: ydotool not found for Wayland key injection")
	}
	b.mu.Lock()
	conn := b.xconn
	b.mu.Unlock()
	if conn == nil {
		return errors.New("platform/linux: X11 connection unavailable for XTest key injection")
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
		if _, err := exec.LookPath("ydotool"); err == nil {
			args := make([]string, 0, n*2+1)
			args = append(args, "key")
			for range n {
				args = append(args, "14:1", "14:0")
			}
			return exec.Command("ydotool", args...).Run()
		}
		return errors.New("platform/linux: neither wtype nor ydotool found for Wayland backspace")
	}
	b.mu.Lock()
	hasXConn := b.xconn != nil
	b.mu.Unlock()
	if hasXConn {
		for range n {
			if err := b.InjectKey(x11KeyBackSpc, true); err != nil {
				return err
			}
			if err := b.InjectKey(x11KeyBackSpc, false); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := exec.LookPath("xdotool"); err == nil {
		return exec.Command("xdotool", "key", "--clearmodifiers", "--repeat", fmt.Sprintf("%d", n), "BackSpace").Run()
	}
	return errors.New("platform/linux: neither X11 XTest connection nor xdotool available for Backspace")
}

func (b *linuxBackend) TypeText(text string) error {
	if text == "" {
		return nil
	}
	if b.isWayland {
		if _, err := exec.LookPath("wtype"); err == nil {
			return exec.Command("wtype", "--", text).Run()
		}
		return b.PasteText(context.Background(), text)
	}
	if _, err := exec.LookPath("xdotool"); err == nil {
		return exec.Command("xdotool", "type", "--clearmodifiers", "--", text).Run()
	}
	return b.PasteText(context.Background(), text)
}

func hashTextToken(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func (b *linuxBackend) PasteText(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	if b.isWayland {
		if _, err := exec.LookPath("wl-copy"); err != nil {
			return errors.New("platform/linux: wl-copy not found on Wayland")
		}
		_, errWtype := exec.LookPath("wtype")
		_, errYdotool := exec.LookPath("ydotool")
		if errWtype != nil && errYdotool != nil {
			return errors.New("platform/linux: neither wtype nor ydotool found for Wayland paste")
		}
		readCur := func() string {
			s, _ := readCmdStdout("wl-paste")
			return s
		}
		gen, tok, err := b.clipLease.ExecutePasteLocked(
			func(shouldSnapshot func(uint64) bool) (string, uint64, error) {
				curStr := readCur()
				needSnapshot := shouldSnapshot(hashTextToken(curStr))
				var snap string
				if needSnapshot {
					if typesOut, err := readCmdStdout("wl-paste", "--list-types"); err == nil && hasNonTextMIME(typesOut) {
						return "", 0, ErrClipboardRichContentPreserved
					}
					snap = curStr
				}
				if err := writeCmdStdin("wl-copy", text); err != nil {
					return "", 0, err
				}
				return snap, hashTextToken(text), nil
			},
		)
		if err != nil {
			return err
		}
		var injectErr error
		if errWtype == nil {
			injectErr = exec.Command("wtype", "-M", "ctrl", "-k", "v", "-m", "ctrl").Run()
		} else {
			injectErr = exec.Command("ydotool", "key", "29:1", "47:1", "47:0", "29:0").Run()
		}
		if injectErr != nil {
			_ = b.clipLease.CompleteRestore(gen, tok, func(expected uint64, orig string) error {
				if hashTextToken(readCur()) == expected {
					return writeCmdStdin("wl-copy", orig)
				}
				return nil
			})
			return fmt.Errorf("platform/linux: Wayland Ctrl+V injection failed: %w", injectErr)
		}
		go func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(PasteRestoreDelay):
			}
			_ = b.clipLease.CompleteRestore(gen, tok, func(expected uint64, orig string) error {
				if typesOut, err := readCmdStdout("wl-paste", "--list-types"); err == nil && hasNonTextMIME(typesOut) {
					return nil
				}
				if hashTextToken(readCur()) == expected {
					return writeCmdStdin("wl-copy", orig)
				}
				return nil
			})
		}()
		return nil
	}

	copyBin := ""
	copyArgs := []string{}
	pasteBin := ""
	pasteArgs := []string{}
	isXclip := false
	if _, err := exec.LookPath("xclip"); err == nil {
		isXclip = true
		copyBin, copyArgs = "xclip", []string{"-selection", "clipboard"}
		pasteBin, pasteArgs = "xclip", []string{"-selection", "clipboard", "-o"}
	} else if _, err := exec.LookPath("xsel"); err == nil {
		copyBin, copyArgs = "xsel", []string{"--clipboard", "--input"}
		pasteBin, pasteArgs = "xsel", []string{"--clipboard", "--output"}
	}
	if copyBin == "" {
		return fmt.Errorf("platform/linux: no clipboard tool found (install xclip, xsel, or wl-clipboard)")
	}
	_, errXdotool := exec.LookPath("xdotool")
	b.mu.Lock()
	hasXConn := b.xconn != nil
	b.mu.Unlock()
	if errXdotool != nil && !hasXConn {
		return errors.New("platform/linux: neither xdotool nor X11 XTest connection available for X11 paste")
	}

	readCur := func() string {
		s, _ := readCmdStdout(pasteBin, pasteArgs...)
		return s
	}
	gen, tok, err := b.clipLease.ExecutePasteLocked(
		func(shouldSnapshot func(uint64) bool) (string, uint64, error) {
			curStr := readCur()
			needSnapshot := shouldSnapshot(hashTextToken(curStr))
			var snap string
			if needSnapshot {
				if isXclip {
					if targetsOut, err := readCmdStdout("xclip", "-selection", "clipboard", "-t", "TARGETS", "-o"); err == nil && hasNonTextMIME(targetsOut) {
						return "", 0, ErrClipboardRichContentPreserved
					}
				}
				snap = curStr
			}
			if err := writeCmdStdin(copyBin, text, copyArgs...); err != nil {
				return "", 0, err
			}
			return snap, hashTextToken(text), nil
		},
	)
	if err != nil {
		return err
	}
	var injectErr error
	if errXdotool == nil {
		injectErr = exec.Command("xdotool", "key", "--clearmodifiers", "ctrl+v").Run()
	} else {
		// X11 XTest fallback: Control_L (37) + v (55)
		injectErr = errors.Join(
			b.InjectKey(37, true),
			b.InjectKey(55, true),
			b.InjectKey(55, false),
			b.InjectKey(37, false),
		)
	}
	if injectErr != nil {
		_ = b.clipLease.CompleteRestore(gen, tok, func(expected uint64, orig string) error {
			if hashTextToken(readCur()) == expected {
				return writeCmdStdin(copyBin, orig, copyArgs...)
			}
			return nil
		})
		return fmt.Errorf("platform/linux: X11 Ctrl+V injection failed: %w", injectErr)
	}
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(PasteRestoreDelay):
		}
		_ = b.clipLease.CompleteRestore(gen, tok, func(expected uint64, orig string) error {
			if isXclip {
				if targetsOut, err := readCmdStdout("xclip", "-selection", "clipboard", "-t", "TARGETS", "-o"); err == nil && hasNonTextMIME(targetsOut) {
					return nil
				}
			}
			if hashTextToken(readCur()) == expected {
				return writeCmdStdin(copyBin, orig, copyArgs...)
			}
			return nil
		})
	}()
	return nil
}

func hasNonTextMIME(list string) bool {
	for _, line := range strings.Split(list, "\n") {
		m := strings.ToLower(strings.TrimSpace(line))
		if m == "" {
			continue
		}
		if strings.HasPrefix(m, "image/") || m == "text/html" || m == "text/rtf" || m == "application/rtf" {
			return true
		}
	}
	return false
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

func (b *linuxBackend) FrontApplication() FrontApp {
	if b.isWayland {
		return FrontApp{}
	}
	b.mu.Lock()
	conn := b.xconn
	b.mu.Unlock()
	if conn != nil {
		if win := x11ActiveWindow(conn); win != 0 {
			return FrontApp{Handle: uintptr(win)}
		}
	}
	if os.Getenv("DISPLAY") != "" {
		if tmpConn, err := xgb.NewConn(); err == nil {
			defer tmpConn.Close()
			if win := x11ActiveWindow(tmpConn); win != 0 {
				return FrontApp{Handle: uintptr(win)}
			}
		}
	}
	return FrontApp{}
}

func x11ActiveWindow(conn *xgb.Conn) uint32 {
	atomRep, err := xproto.InternAtom(conn, true, uint16(len("_NET_ACTIVE_WINDOW")), "_NET_ACTIVE_WINDOW").Reply()
	if err != nil || atomRep == nil || atomRep.Atom == xproto.AtomNone {
		return 0
	}
	root := xproto.Setup(conn).DefaultScreen(conn).Root
	prop, err := xproto.GetProperty(conn, false, root, atomRep.Atom, xproto.AtomWindow, 0, 1).Reply()
	if err != nil || prop == nil || len(prop.Value) < 4 {
		return 0
	}
	return xgb.Get32(prop.Value[:4])
}

func (b *linuxBackend) RestoreFrontApp(app FrontApp) error {
	if !b.isWayland && app.Handle != 0 {
		if _, err := exec.LookPath("xdotool"); err == nil {
			_ = exec.Command("xdotool", "windowactivate", strconv.FormatUint(uint64(app.Handle), 10)).Run()
		}
	}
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
	case x11KeyReturn, 104:
		return SpecialEnter
	case x11KeyUp:
		return SpecialUp
	case x11KeyDown:
		return SpecialDown
	case 23:
		return SpecialTab
	case 19, 90:
		return SpecialDigit0
	case 10, 87:
		return SpecialDigit1
	case 11, 88:
		return SpecialDigit2
	case 12, 89:
		return SpecialDigit3
	case 13, 83:
		return SpecialDigit4
	case 14, 84:
		return SpecialDigit5
	case 15, 85:
		return SpecialDigit6
	case 16, 79:
		return SpecialDigit7
	case 17, 80:
		return SpecialDigit8
	case 18, 81:
		return SpecialDigit9
	default:
		return SpecialNone
	}
}

// IsNavigationKey reports whether code moves the text caret or switches focused fields.
func IsNavigationKey(code uint32) bool {
	switch code {
	case 22, 23, 110, 111, 112, 113, 114, 115, 116, 117, 119:
		return true
	default:
		return false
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

var linuxHookActive atomic.Bool

// IsHotkeyHookActive reports whether a Linux X11/Wayland hotkey listener is active.
func IsHotkeyHookActive() bool {
	return linuxHookActive.Load()
}

// IsProcessElevated reports false on Linux (Windows UIPI concept does not apply).
func IsProcessElevated() bool { return false }
