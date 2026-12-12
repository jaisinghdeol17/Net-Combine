package ui

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmNull            = 0x0000
	wmLButtonUp       = 0x0202
	wmLButtonDblClk   = 0x0203
	wmRButtonUp       = 0x0205
	wmContextMenu     = 0x007B

	wmApp         = 0x8000
	wmTrayIcon    = wmApp + 101
	wmTrayQuit    = wmApp + 102
	wmTrayBalloon = wmApp + 103

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo    = 0x00000001
	niifNoSound = 0x00000010

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfSeparator = 0x00000800
	mfChecked   = 0x00000008

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100

	wsPopup = 0x80000000

	trayCmdOpen      = 1001
	trayCmdToggle    = 1002
	trayCmdExit      = 1003
	trayCmdAutoStart = 1004
)

var (
	user32DLL   = windows.NewLazySystemDLL("user32.dll")
	shell32DLL  = windows.NewLazySystemDLL("shell32.dll")
	kernel32DLL = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW    = user32DLL.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32DLL.NewProc("CreateWindowExW")
	procDestroyWindow       = user32DLL.NewProc("DestroyWindow")
	procDefWindowProcW      = user32DLL.NewProc("DefWindowProcW")
	procGetMessageW         = user32DLL.NewProc("GetMessageW")
	procTranslateMessage    = user32DLL.NewProc("TranslateMessage")
	procDispatchMessageW    = user32DLL.NewProc("DispatchMessageW")
	procPostMessageW        = user32DLL.NewProc("PostMessageW")
	procPostQuitMessage     = user32DLL.NewProc("PostQuitMessage")
	procRegisterWindowMsgW  = user32DLL.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu     = user32DLL.NewProc("CreatePopupMenu")
	procAppendMenuW         = user32DLL.NewProc("AppendMenuW")
	procSetMenuDefaultItem  = user32DLL.NewProc("SetMenuDefaultItem")
	procTrackPopupMenu      = user32DLL.NewProc("TrackPopupMenu")
	procDestroyMenu         = user32DLL.NewProc("DestroyMenu")
	procGetCursorPos        = user32DLL.NewProc("GetCursorPos")
	procSetForegroundWindow = user32DLL.NewProc("SetForegroundWindow")
	procShowWindow          = user32DLL.NewProc("ShowWindow")
	procIsIconic            = user32DLL.NewProc("IsIconic")
	procShellNotifyIconW    = shell32DLL.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW    = kernel32DLL.NewProc("GetModuleHandleW")

	trayClassOnce     sync.Once
	trayClassErr      error
	trayWndProcCB     = syscall.NewCallback(trayWndProc)
	taskbarCreatedMsg uint32

	trayInstancesMu sync.RWMutex
	trayInstances   = make(map[uintptr]*trayController)
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type winPoint struct {
	x int32
	y int32
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      winPoint
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uTimeoutVersion  uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     uintptr
}

type trayStatusSnapshot struct {
	Running     bool
	Starting    bool
	Elevated    bool
	ActiveLinks int
	TotalLinks  int
}

type trayHooks struct {
	onOpen            func()
	onToggleCombine   func()
	onExit            func()
	getStatus         func() trayStatusSnapshot
	isAutoStart       func() bool
	onToggleAutoStart func()
}

type trayController struct {
	hooks trayHooks

	mu          sync.Mutex
	hwnd        uintptr
	iconH       uintptr
	tooltip     string
	iconAdded   bool
	closed      bool
	balloonText [2]string
}

func formatTrayTooltip(st trayStatusSnapshot) string {
	switch {
	case st.Running:
		return fmt.Sprintf("NetCombine — Combining Active (%d/%d Links)", st.ActiveLinks, st.TotalLinks)
	case st.Starting:
		return "NetCombine — Connecting..."
	case !st.Elevated:
		return "NetCombine — Admin Required"
	default:
		return fmt.Sprintf("NetCombine — Ready (%d %s)", st.ActiveLinks, plural(st.ActiveLinks, "Link", "Links"))
	}
}

func newTrayController(hooks trayHooks, initial trayStatusSnapshot) *trayController {
	smallH, _ := loadAppHIcons()
	t := &trayController{
		hooks:   hooks,
		iconH:   smallH,
		tooltip: formatTrayTooltip(initial),
	}
	ready := make(chan struct{})
	go t.runLoop(ready)
	<-ready
	return t
}

func (t *trayController) runLoop(ready chan<- struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	classNamePtr, _ := windows.UTF16PtrFromString("NetCombineTrayWindow")
	hInst, _, _ := procGetModuleHandleW.Call(0)

	trayClassOnce.Do(func() {
		if msgID, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("TaskbarCreated")))); msgID != 0 {
			taskbarCreatedMsg = uint32(msgID)
		}
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   trayWndProcCB,
			hInstance:     hInst,
			lpszClassName: classNamePtr,
		}
		atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			trayClassErr = err
		}
	})

	if trayClassErr != nil {
		close(ready)
		return
	}

	titlePtr, _ := windows.UTF16PtrFromString("NetCombineTray")
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(classNamePtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsPopup,
		0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		close(ready)
		return
	}

	trayInstancesMu.Lock()
	trayInstances[hwnd] = t
	trayInstancesMu.Unlock()

	t.mu.Lock()
	t.hwnd = hwnd
	t.mu.Unlock()

	t.ensureTrayIcon()
	close(ready)

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (t *trayController) ensureTrayIcon() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hwnd == 0 || t.closed {
		return
	}
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = t.hwnd
	nid.uID = 1
	nid.uFlags = nifMessage | nifIcon | nifTip
	nid.uCallbackMessage = wmTrayIcon
	nid.hIcon = t.iconH
	copyUTF16(nid.szTip[:], t.tooltip)

	ok, _, _ := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	if ok != 0 {
		t.iconAdded = true
	}
}

func (t *trayController) SetStatus(st trayStatusSnapshot) {
	tip := formatTrayTooltip(st)

	t.mu.Lock()
	if t.hwnd == 0 || t.closed || tip == t.tooltip {
		t.mu.Unlock()
		return
	}
	t.tooltip = tip
	added := t.iconAdded
	hwnd := t.hwnd
	iconH := t.iconH
	t.mu.Unlock()

	if !added {
		return
	}

	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = 1
	nid.uFlags = nifTip | nifIcon
	nid.hIcon = iconH
	copyUTF16(nid.szTip[:], tip)
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (t *trayController) ShowBalloon(title, body string) {
	t.mu.Lock()
	if t.hwnd == 0 || t.closed {
		t.mu.Unlock()
		return
	}
	hwnd := t.hwnd
	t.balloonText = [2]string{title, body}
	t.mu.Unlock()

	_, _, _ = procPostMessageW.Call(hwnd, wmTrayBalloon, 0, 0)
}

func (t *trayController) deliverBalloon() {
	t.mu.Lock()
	if t.hwnd == 0 || t.closed || !t.iconAdded {
		t.mu.Unlock()
		return
	}
	hwnd := t.hwnd
	iconH := t.iconH
	tip := t.tooltip
	title := t.balloonText[0]
	body := t.balloonText[1]
	t.mu.Unlock()

	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = 1
	nid.uFlags = nifInfo | nifTip | nifIcon
	nid.hIcon = iconH
	nid.dwInfoFlags = niifInfo | niifNoSound
	copyUTF16(nid.szTip[:], tip)
	copyUTF16(nid.szInfoTitle[:], title)
	copyUTF16(nid.szInfo[:], body)
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (t *trayController) removeIcon() {
	t.mu.Lock()
	hwnd := t.hwnd
	added := t.iconAdded
	t.iconAdded = false
	t.mu.Unlock()

	if hwnd != 0 && added {
		var nid notifyIconDataW
		nid.cbSize = uint32(unsafe.Sizeof(nid))
		nid.hWnd = hwnd
		nid.uID = 1
		_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	}
}

func (t *trayController) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	hwnd := t.hwnd
	t.mu.Unlock()

	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmTrayQuit, 0, 0)
	}
}

func (t *trayController) showContextMenu() {
	t.mu.Lock()
	hwnd := t.hwnd
	closed := t.closed
	t.mu.Unlock()
	if hwnd == 0 || closed {
		return
	}

	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	var st trayStatusSnapshot
	if t.hooks.getStatus != nil {
		st = t.hooks.getStatus()
	}

	toggleLabel := "Start Combining"
	toggleFlags := uintptr(mfString)
	switch {
	case st.Running:
		toggleLabel = "Stop Combining"
	case st.Starting:
		toggleLabel = "Connecting..."
		toggleFlags = mfString | mfGrayed
	case !st.Elevated:
		toggleLabel = "Start Combining (Admin Required)"
		toggleFlags = mfString | mfGrayed
	case st.ActiveLinks == 0:
		toggleLabel = "Start Combining (No Active Links)"
		toggleFlags = mfString | mfGrayed
	}

	appendMenuStr := func(flags uintptr, id uintptr, text string) {
		var txtPtr uintptr
		if text != "" {
			txtPtr = uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(text)))
		}
		_, _, _ = procAppendMenuW.Call(hMenu, flags, id, txtPtr)
	}

	appendMenuStr(mfString, trayCmdOpen, "Open NetCombine")
	_, _, _ = procSetMenuDefaultItem.Call(hMenu, trayCmdOpen, 0)
	appendMenuStr(mfSeparator, 0, "")
	appendMenuStr(toggleFlags, trayCmdToggle, toggleLabel)
	appendMenuStr(mfSeparator, 0, "")
	if t.hooks.isAutoStart != nil {
		flags := uintptr(mfString)
		if t.hooks.isAutoStart() {
			flags |= mfChecked
		}
		appendMenuStr(flags, trayCmdAutoStart, "Start with Windows")
		appendMenuStr(mfSeparator, 0, "")
	}
	appendMenuStr(mfString, trayCmdExit, "Exit NetCombine")

	var pt winPoint
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(hwnd)

	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		tpmReturnCmd|tpmNoNotify|tpmRightButton|tpmBottomAlign,
		uintptr(pt.x),
		uintptr(pt.y),
		0,
		hwnd,
		0,
	)
	_, _, _ = procPostMessageW.Call(hwnd, wmNull, 0, 0)

	switch cmd {
	case trayCmdOpen:
		if t.hooks.onOpen != nil {
			go t.hooks.onOpen()
		}
	case trayCmdToggle:
		if t.hooks.onToggleCombine != nil {
			go t.hooks.onToggleCombine()
		}
	case trayCmdAutoStart:
		if t.hooks.onToggleAutoStart != nil {
			go t.hooks.onToggleAutoStart()
		}
	case trayCmdExit:
		if t.hooks.onExit != nil {
			go t.hooks.onExit()
		}
	}
}

func trayWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	trayInstancesMu.RLock()
	t := trayInstances[hwnd]
	trayInstancesMu.RUnlock()

	if t == nil {
		ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
		return ret
	}

	if taskbarCreatedMsg != 0 && uint32(msg) == taskbarCreatedMsg {
		t.ensureTrayIcon()
		return 0
	}

	switch uint32(msg) {
	case wmTrayIcon:
		ev := uint32(lParam & 0xFFFF)
		switch ev {
		case wmLButtonUp, wmLButtonDblClk:
			if t.hooks.onOpen != nil {
				go t.hooks.onOpen()
			}
		case wmRButtonUp, wmContextMenu:
			t.showContextMenu()
		}
		return 0
	case wmTrayBalloon:
		t.deliverBalloon()
		return 0
	case wmQueryEndSession:
		return 1
	case wmEndSession:
		if wParam != 0 && t.hooks.onExit != nil {
			go t.hooks.onExit()
		}
		return 0
	case wmTrayQuit, wmClose:
		t.removeIcon()
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		trayInstancesMu.Lock()
		delete(trayInstances, hwnd)
		trayInstancesMu.Unlock()
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return ret
}

func copyUTF16(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	u16, err := windows.UTF16FromString(s)
	if err != nil {
		dst[0] = 0
		return
	}
	n := len(u16)
	if n > len(dst) {
		n = len(dst)
	}
	copy(dst[:n], u16[:n])
	dst[len(dst)-1] = 0
}

func showAndFocusNativeWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	const (
		swShow    = 5
		swRestore = 9
	)
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
	} else {
		_, _, _ = procShowWindow.Call(hwnd, swShow)
	}
	_, _, _ = procSetForegroundWindow.Call(hwnd)
}

func hideNativeWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	const swHide = 0
	_, _, _ = procShowWindow.Call(hwnd, swHide)
}
