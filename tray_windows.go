//go:build windows

package main

import (
	"fmt"
	"image/color"
	"math"
	"runtime"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The tray icon belongs to a hidden window of its own, on a thread of its own.
// Gio has no tray icons.

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	shell32  = windows.NewLazySystemDLL("shell32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procAllowSetForegroundWindow     = user32.NewProc("AllowSetForegroundWindow")
	procAppendMenuW                  = user32.NewProc("AppendMenuW")
	procCreateIconIndirect           = user32.NewProc("CreateIconIndirect")
	procCreatePopupMenu              = user32.NewProc("CreatePopupMenu")
	procCreateWindowExW              = user32.NewProc("CreateWindowExW")
	procDefWindowProcW               = user32.NewProc("DefWindowProcW")
	procDestroyMenu                  = user32.NewProc("DestroyMenu")
	procDispatchMessageW             = user32.NewProc("DispatchMessageW")
	procFindWindowW                  = user32.NewProc("FindWindowW")
	procGetMessageW                  = user32.NewProc("GetMessageW")
	procGetSystemMetrics             = user32.NewProc("GetSystemMetrics")
	procIsIconic                     = user32.NewProc("IsIconic")
	procPostMessageW                 = user32.NewProc("PostMessageW")
	procRegisterClassExW             = user32.NewProc("RegisterClassExW")
	procRegisterWindowMessageW       = user32.NewProc("RegisterWindowMessageW")
	procSendMessageW                 = user32.NewProc("SendMessageW")
	procSetForegroundWindow          = user32.NewProc("SetForegroundWindow")
	procSetMenuDefaultItem           = user32.NewProc("SetMenuDefaultItem")
	procSetThreadDpiAwarenessContext = user32.NewProc("SetThreadDpiAwarenessContext")
	procShowWindowAsync              = user32.NewProc("ShowWindowAsync")
	procTrackPopupMenuEx             = user32.NewProc("TrackPopupMenuEx")
	procTranslateMessage             = user32.NewProc("TranslateMessage")

	procShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")

	procCreateBitmap     = gdi32.NewProc("CreateBitmap")
	procCreateDIBSection = gdi32.NewProc("CreateDIBSection")
	procDeleteObject     = gdi32.NewProc("DeleteObject")

	procFreeConsole           = kernel32.NewProc("FreeConsole")
	procGetConsoleProcessList = kernel32.NewProc("GetConsoleProcessList")
	procGetModuleHandleW      = kernel32.NewProc("GetModuleHandleW")
)

const (
	trayClass = "cloudflare-ddns-tray"

	wmNull        = 0x0000
	wmContextMenu = 0x007b
	wmApp         = 0x8000

	// Messages of the tray window.
	wmTray    = wmApp + 1 // something happened to the icon
	wmShow    = wmApp + 2 // another instance asks to open the window
	wmRefresh = wmApp + 3 // the status changed
	wmRemove  = wmApp + 4 // the program ends

	ninSelect    = 0x0400 // the icon was clicked
	ninKeySelect = 0x0401 // the icon was selected with the keyboard

	nimAdd        = 0
	nimModify     = 1
	nimDelete     = 2
	nimSetVersion = 4

	nifMessage  = 0x01
	nifIcon     = 0x02
	nifTip      = 0x04
	nifShowTip  = 0x80
	iconVersion = 4

	mfString    = 0x0000
	mfGrayed    = 0x0001
	mfSeparator = 0x0800

	tpmRightButton = 0x0002
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100

	smCxSmIcon = 49
	swRestore  = 9
	swShow     = 5

	asfwAny = ^uintptr(0)

	dpiAwarePerMonitorV2 = ^uintptr(3) // -4
)

// Menu commands.
const (
	cmdOpen = iota + 1
	cmdUpdate
	cmdPause
	cmdQuit
)

type point struct{ X, Y int32 }

type msg struct {
	Hwnd    windows.HWND
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
	Private uint32
}

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type notifyIconData struct {
	Size             uint32
	Wnd              windows.HWND
	ID               uint32
	Flags            uint32
	CallbackMessage  uint32
	Icon             windows.Handle
	Tip              [128]uint16
	State            uint32
	StateMask        uint32
	Info             [256]uint16
	TimeoutOrVersion uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GUIDItem         windows.GUID
	BalloonIcon      windows.Handle
}

type iconInfo struct {
	IsIcon   int32
	XHotspot uint32
	YHotspot uint32
	Mask     windows.Handle
	Color    windows.Handle
}

type bitmapInfo struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
	Colors        [1]uint32
}

// trayActions are what the tray does. They are called on the tray's thread and
// must not block.
type trayActions struct {
	open      func()
	updateNow func()
	setPaused func(bool)
	quit      func()
	status    func() status
}

type tray struct {
	actions trayActions
	hwnd    windows.HWND
	icons   map[health]windows.Handle

	// taskbarCreated is sent when Explorer starts again, which forgets the icon.
	taskbarCreated uint32

	// What the icon shows. Only the tray's thread uses these.
	health health
	tip    string
}

// theTray is the only tray. The window procedure has no other way to find it.
var theTray *tray

// startTray shows the tray icon.
func startTray(actions trayActions) (*tray, error) {
	t := &tray{actions: actions, health: -1}
	theTray = t

	started := make(chan error)
	go t.loop(started)
	if err := <-started; err != nil {
		return nil, err
	}

	return t, nil
}

func (t *tray) loop(started chan<- error) {
	// Window messages arrive on the thread that made the window.
	runtime.LockOSThread()
	procSetThreadDpiAwarenessContext.Call(dpiAwarePerMonitorV2)

	if err := t.create(); err != nil {
		started <- err
		return
	}

	started <- nil

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}

		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (t *tray) create() error {
	instance, _, _ := procGetModuleHandleW.Call(0)
	class := windows.StringToUTF16Ptr(trayClass)

	wc := wndClassEx{
		WndProc:   windows.NewCallback(trayProc),
		Instance:  windows.Handle(instance),
		ClassName: class,
	}
	wc.Size = uint32(unsafe.Sizeof(wc))

	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("registering the tray window: %w", err)
	}

	// An ordinary window that is never shown. Message-only windows don't get
	// the message that Explorer started again.
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, 0, 0, instance, 0)
	if hwnd == 0 {
		return fmt.Errorf("creating the tray window: %w", err)
	}

	t.hwnd = windows.HWND(hwnd)

	msgName := windows.StringToUTF16Ptr("TaskbarCreated")
	r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(msgName)))
	t.taskbarCreated = uint32(r)

	size, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	t.icons = map[health]windows.Handle{}
	for _, h := range []health{healthUnknown, healthOK, healthFailing, healthPaused} {
		icon, err := makeIcon(max(int(size), 16), healthColor(h))
		if err != nil {
			return err
		}

		t.icons[h] = icon
	}

	// Explorer may not be running yet. TaskbarCreated tells when it is.
	t.show(nimAdd)
	return nil
}

// show adds the icon, or changes it to match the status.
func (t *tray) show(action uintptr) {
	s := t.actions.status()
	t.health, t.tip = s.health(), trayTip(s)

	nid := t.data()
	nid.Flags = nifMessage | nifIcon | nifTip | nifShowTip
	nid.CallbackMessage = wmTray
	nid.Icon = t.icons[t.health]
	copy(nid.Tip[:len(nid.Tip)-1], utf16.Encode([]rune(t.tip)))

	r, _, _ := procShellNotifyIconW.Call(action, uintptr(unsafe.Pointer(&nid)))
	if r != 0 && action == nimAdd {
		nid.TimeoutOrVersion = iconVersion
		procShellNotifyIconW.Call(nimSetVersion, uintptr(unsafe.Pointer(&nid)))
	}
}

func trayTip(s status) string {
	tip := "cloudflare-ddns: " + s.headline()
	if s.DryRun {
		tip += " (dry run)"
	}

	return tip
}

func (t *tray) data() notifyIconData {
	nid := notifyIconData{Wnd: t.hwnd, ID: 1}
	nid.Size = uint32(unsafe.Sizeof(nid))
	return nid
}

// refresh updates the icon soon. It can be called from any goroutine.
func (t *tray) refresh() {
	procPostMessageW.Call(uintptr(t.hwnd), wmRefresh, 0, 0)
}

// remove takes the icon away, and waits until it is gone.
func (t *tray) remove() {
	procSendMessageW.Call(uintptr(t.hwnd), wmRemove, 0, 0)
}

func trayProc(hwnd, message, wParam, lParam uintptr) uintptr {
	t := theTray

	switch message {
	case wmTray:
		switch lParam & 0xffff {
		case ninSelect, ninKeySelect:
			t.actions.open()

		case wmContextMenu:
			// The position is in wParam, as two signed 16 bit numbers.
			t.menu(int32(int16(wParam)), int32(int16(wParam>>16)))
		}

		return 0

	case wmShow:
		t.actions.open()
		return 0

	case wmRefresh:
		s := t.actions.status()
		if s.health() != t.health || trayTip(s) != t.tip {
			t.show(nimModify)
		}

		return 0

	case wmRemove:
		nid := t.data()
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
		return 0
	}

	if t != nil && t.taskbarCreated != 0 && message == uintptr(t.taskbarCreated) {
		t.show(nimAdd)
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, message, wParam, lParam)
	return r
}

func (t *tray) menu(x, y int32) {
	s := t.actions.status()

	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	pause := "Pause"
	if s.Paused {
		pause = "Resume"
	}

	var update uintptr = mfString
	if s.Busy {
		update |= mfGrayed
	}

	appendMenu(menu, mfString, cmdOpen, "Open")
	appendMenu(menu, update, cmdUpdate, "Update now")
	appendMenu(menu, mfString, cmdPause, pause)
	appendMenu(menu, mfSeparator, 0, "")
	appendMenu(menu, mfString, cmdQuit, "Quit")
	procSetMenuDefaultItem.Call(menu, cmdOpen, 0)

	// Without this, the menu doesn't close when clicking elsewhere.
	procSetForegroundWindow.Call(uintptr(t.hwnd))
	cmd, _, _ := procTrackPopupMenuEx.Call(menu, tpmReturnCmd|tpmNoNotify|tpmRightButton,
		uintptr(x), uintptr(y), uintptr(t.hwnd), 0)
	procPostMessageW.Call(uintptr(t.hwnd), wmNull, 0, 0)

	switch cmd {
	case cmdOpen:
		t.actions.open()

	case cmdUpdate:
		t.actions.updateNow()

	case cmdPause:
		t.actions.setPaused(!s.Paused)

	case cmdQuit:
		t.actions.quit()
	}
}

func appendMenu(menu, flags, id uintptr, text string) {
	var p *uint16
	if text != "" {
		p = windows.StringToUTF16Ptr(text)
	}

	procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(p)))
}

// makeIcon draws a dot in the color of a health, with a white center.
func makeIcon(size int, c color.NRGBA) (windows.Handle, error) {
	bmi := bitmapInfo{
		Width:    int32(size),
		Height:   -int32(size), // top row first
		Planes:   1,
		BitCount: 32,
	}
	bmi.Size = uint32(unsafe.Sizeof(bmi) - unsafe.Sizeof(bmi.Colors))

	var bits unsafe.Pointer
	colorBM, _, err := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bmi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if colorBM == 0 {
		return 0, fmt.Errorf("drawing the tray icon: %w", err)
	}
	defer procDeleteObject.Call(colorBM)

	pixels := unsafe.Slice((*[4]byte)(bits), size*size)
	center := float64(size) / 2
	outer, inner := center-0.5, center*0.4

	for y := range size {
		for x := range size {
			// Coverage of the pixel by the dot and by its center, from 4x4 samples.
			var dot, white float64
			for sy := range 4 {
				for sx := range 4 {
					d := math.Hypot(float64(x)+(float64(sx)+0.5)/4-center, float64(y)+(float64(sy)+0.5)/4-center)
					if d <= outer {
						dot++
					}

					if d <= inner {
						white++
					}
				}
			}

			if dot == 0 {
				continue
			}

			dot, white = dot/16, white/16
			mix := func(v uint8) byte { return byte(float64(v)*(1-white/dot) + 255*white/dot + 0.5) }

			pixels[y*size+x] = [4]byte{mix(c.B), mix(c.G), mix(c.R), byte(dot*255 + 0.5)} // BGRA
		}
	}

	// The mask is unused with an alpha channel, but must exist. Its rows are
	// padded to 16 bits.
	mask := make([]byte, (size+15)/16*2*size)
	maskBM, _, err := procCreateBitmap.Call(uintptr(size), uintptr(size), 1, 1, uintptr(unsafe.Pointer(&mask[0])))
	if maskBM == 0 {
		return 0, fmt.Errorf("drawing the tray icon: %w", err)
	}
	defer procDeleteObject.Call(maskBM)

	info := iconInfo{IsIcon: 1, Mask: windows.Handle(maskBM), Color: windows.Handle(colorBM)}
	icon, _, err := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&info)))
	if icon == 0 {
		return 0, fmt.Errorf("drawing the tray icon: %w", err)
	}

	return windows.Handle(icon), nil
}

// showRunning asks a gui that is already running to open its window. It
// returns false if there is none.
func showRunning() bool {
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(trayClass))), 0)
	if hwnd == 0 {
		return false
	}

	// This program was just started by the user, so it may bring a window to
	// the front, and pass that on.
	procAllowSetForegroundWindow.Call(asfwAny)
	procPostMessageW.Call(hwnd, wmShow, 0, 0)
	return true
}

// raiseWindow brings a window to the front, also if it is minimized. It doesn't
// wait for the window's thread, and does nothing if the window is gone.
func raiseWindow(hwnd windows.HWND) {
	show := uintptr(swShow)
	if r, _, _ := procIsIconic.Call(uintptr(hwnd)); r != 0 {
		show = swRestore
	}

	procShowWindowAsync.Call(uintptr(hwnd), show)
	procSetForegroundWindow.Call(uintptr(hwnd))
}

// detachConsole closes the console window if it was opened just for this
// program, as when it is started from Explorer or a shortcut. A console that
// it shares with a shell stays.
func detachConsole() {
	var pids [2]uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	if n == 1 {
		procFreeConsole.Call()
	}
}

func healthColor(h health) color.NRGBA {
	switch h {
	case healthOK:
		return color.NRGBA{R: 0x2e, G: 0x7d, B: 0x32, A: 0xff}

	case healthFailing:
		return color.NRGBA{R: 0xd3, G: 0x2f, B: 0x2f, A: 0xff}

	case healthPaused:
		return color.NRGBA{R: 0x9e, G: 0x9e, B: 0x9e, A: 0xff}
	}

	return color.NRGBA{R: 0x60, G: 0x7d, B: 0x8b, A: 0xff}
}
