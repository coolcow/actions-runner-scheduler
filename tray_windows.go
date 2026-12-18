package main

import (
	"embed"
	"fmt"
	"os"
	"os/exec"
	goruntime "runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/coolcow/arsch/internal/manager"
)

// The icon of a Windows node in the notification area, with the Win32 API through syscall (no
// dependency): its tooltip says what the node does, a click opens the status page, its menu opens
// the page or the log file or quits the node after asking.

//go:embed trayicon/*.png
var trayIcons embed.FS

var (
	user32  = syscall.NewLazyDLL("user32.dll")
	shell32 = syscall.NewLazyDLL("shell32.dll")
	kernel  = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassEx          = user32.NewProc("RegisterClassExW")
	procCreateWindowEx           = user32.NewProc("CreateWindowExW")
	procDefWindowProc            = user32.NewProc("DefWindowProcW")
	procDestroyWindow            = user32.NewProc("DestroyWindow")
	procGetMessage               = user32.NewProc("GetMessageW")
	procTranslateMessage         = user32.NewProc("TranslateMessage")
	procDispatchMessage          = user32.NewProc("DispatchMessageW")
	procPostMessage              = user32.NewProc("PostMessageW")
	procPostQuitMessage          = user32.NewProc("PostQuitMessage")
	procRegisterWindowMessage    = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu          = user32.NewProc("CreatePopupMenu")
	procAppendMenu               = user32.NewProc("AppendMenuW")
	procSetMenuDefaultItem       = user32.NewProc("SetMenuDefaultItem")
	procTrackPopupMenu           = user32.NewProc("TrackPopupMenu")
	procDestroyMenu              = user32.NewProc("DestroyMenu")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procGetCursorPos             = user32.NewProc("GetCursorPos")
	procMessageBox               = user32.NewProc("MessageBoxW")
	procGetSystemMetrics         = user32.NewProc("GetSystemMetrics")
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon              = user32.NewProc("DestroyIcon")
	procShellNotifyIcon          = shell32.NewProc("Shell_NotifyIconW")
	procShellExecute             = shell32.NewProc("ShellExecuteW")
	procGetModuleHandle          = kernel.NewProc("GetModuleHandleW")
	procGetConsoleWindow         = kernel.NewProc("GetConsoleWindow")
	procGetConsoleProcessList    = kernel.NewProc("GetConsoleProcessList")
)

const (
	wmDestroy     = 0x0002
	wmClose       = 0x0010
	wmEndSession  = 0x0016
	wmCommand     = 0x0111
	wmNull        = 0x0000
	wmLButtonUp   = 0x0202
	wmRButtonUp   = 0x0205
	wmContextMenu = 0x007B
	wmApp         = 0x8000
	wmTrayIcon    = wmApp + 1
	wmTrayUpdate  = wmApp + 2
	ninSelect     = 0x0400
	ninKeySelect  = 0x0401

	nimAdd        = 0
	nimModify     = 1
	nimDelete     = 2
	nimSetVersion = 4
	nifMessage    = 0x1
	nifIcon       = 0x2
	nifTip        = 0x4
	nifShowTip    = 0x80
	notifyVersion = 4

	mfString    = 0x0
	mfSeparator = 0x800
	mfGrayed    = 0x1

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmBottomAlign = 0x0020

	mbYesNo         = 0x4
	mbOK            = 0x0
	mbIconQuestion  = 0x20
	mbIconError     = 0x10
	mbIconInfo      = 0x40
	mbDefButton2    = 0x100
	mbSetForeground = 0x10000
	mbTopmost       = 0x40000
	idYes           = 6

	smCxSmIcon = 49

	cmdStatus = 1
	cmdLog    = 2
	cmdQuit   = 3
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   uintptr
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

type point struct{ X, Y int32 }

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
	Private uint32
}

// notifyIconData is NOTIFYICONDATAW as Windows Vista and later know it.
type notifyIconData struct {
	Size            uint32
	Wnd             uintptr
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            uintptr
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
	GUIDItem        [16]byte
	BalloonIcon     uintptr
}

// winTray is the icon of one node process. Its window and the icon live on one locked thread.
type winTray struct {
	hwnd    uintptr
	icon    uintptr
	created uint32 // "TaskbarCreated": Explorer started again, the icon must be added again
	logPath string
	quit    func()

	mu     sync.Mutex
	url    string
	status func() manager.Status
	done   chan struct{}
}

// theTray is the one icon of this process, for the window procedure.
var theTray *winTray

// startTray shows the node's icon; quit runs when the person confirms Quit in its menu.
func startTray(logPath string, quit func()) (trayIcon, error) {
	t := &winTray{logPath: logPath, quit: quit, done: make(chan struct{})}
	ready := make(chan error, 1)
	go t.loop(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	go t.watch()
	return t, nil
}

func (t *winTray) loop(ready chan<- error) {
	goruntime.LockOSThread()
	defer goruntime.UnlockOSThread()
	defer close(t.done)
	if err := t.create(); err != nil {
		ready <- err
		return
	}
	ready <- nil
	var m msg
	for {
		r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	t.notify(nimDelete, 0, "")
	if t.icon != 0 {
		procDestroyIcon.Call(t.icon)
	}
}

func (t *winTray) create() error {
	theTray = t
	inst, _, _ := procGetModuleHandle.Call(0)
	class, _ := syscall.UTF16PtrFromString("ArschNodeTray")
	wc := wndClassEx{WndProc: syscall.NewCallback(trayWndProc), Instance: inst, ClassName: class}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if r, _, err := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("tray: register window class: %w", err)
	}
	title, _ := syscall.UTF16PtrFromString("Actions Runner Scheduler")
	// A window that is never shown: the icon and its menu need one.
	hwnd, _, err := procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)), 0,
		0, 0, 0, 0, 0, 0, inst, 0)
	if hwnd == 0 {
		return fmt.Errorf("tray: create window: %w", err)
	}
	t.hwnd = hwnd
	name, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	r, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(name)))
	t.created = uint32(r)
	icon, err := loadTrayIcon()
	if err != nil {
		return err
	}
	t.icon = icon
	if !t.add() {
		// Explorer may not run yet at logon: TaskbarCreated adds the icon when it does.
		fmt.Fprintln(os.Stderr, "tray: the icon could not be added yet")
	}
	return nil
}

func (t *winTray) add() bool {
	if !t.notify(nimAdd, nifMessage|nifIcon|nifTip|nifShowTip, "Actions Runner Scheduler") {
		return false
	}
	nid := t.data()
	nid.Version = notifyVersion
	r, _, _ := procShellNotifyIcon.Call(nimSetVersion, uintptr(unsafe.Pointer(&nid)))
	return r != 0
}

func (t *winTray) data() notifyIconData {
	nid := notifyIconData{Wnd: t.hwnd, ID: 1, CallbackMessage: wmTrayIcon, Icon: t.icon}
	nid.Size = uint32(unsafe.Sizeof(nid))
	return nid
}

func (t *winTray) notify(op uintptr, flags uint32, tip string) bool {
	nid := t.data()
	nid.Flags = flags
	if flags&nifTip != 0 {
		u, _ := syscall.UTF16FromString(tip)
		copy(nid.Tip[:len(nid.Tip)-1], u)
	}
	r, _, _ := procShellNotifyIcon.Call(op, uintptr(unsafe.Pointer(&nid)))
	return r != 0
}

// loadTrayIcon makes the icon of the size Windows uses in the notification area (it grows with
// the display's scale) from the nearest embedded picture.
func loadTrayIcon() (uintptr, error) {
	want, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	size := 16
	for _, s := range []int{16, 20, 24, 32, 40, 48, 64} {
		size = s
		if s >= int(want) {
			break
		}
	}
	png, err := trayIcons.ReadFile(fmt.Sprintf("trayicon/icon-%d.png", size))
	if err != nil {
		return 0, err
	}
	const lrDefaultColor = 0
	h, _, err := procCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&png[0])), uintptr(len(png)), 1, 0x00030000,
		want, want, lrDefaultColor)
	if h == 0 {
		return 0, fmt.Errorf("tray: icon: %w", err)
	}
	return h, nil
}

func trayWndProc(hwnd, message, wParam, lParam uintptr) uintptr {
	t := theTray
	switch {
	case t != nil && message == wmTrayIcon:
		// NOTIFYICON_VERSION_4: the event is in the low word of lParam.
		switch lParam & 0xffff {
		case wmLButtonUp, ninSelect, ninKeySelect:
			t.openStatus()
		case wmRButtonUp, wmContextMenu:
			t.menu()
		}
		return 0
	case t != nil && message == wmTrayUpdate:
		t.mu.Lock()
		status := t.status
		t.mu.Unlock()
		if status != nil {
			t.notify(nimModify, nifTip|nifShowTip, trayTip(status(), time.Now()))
		}
		return 0
	case t != nil && t.created != 0 && uint32(message) == t.created:
		t.add()
		return 0
	case t != nil && message == wmEndSession && wParam != 0:
		// The person logs off or shuts down: end as Quit does, while Windows waits a moment.
		t.quit()
		time.Sleep(3 * time.Second)
		return 0
	case message == wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case message == wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProc.Call(hwnd, message, wParam, lParam)
	return r
}

func (t *winTray) menu() {
	m, _, _ := procCreatePopupMenu.Call()
	if m == 0 {
		return
	}
	defer procDestroyMenu.Call(m)
	t.mu.Lock()
	url := t.url
	t.mu.Unlock()
	item := func(flags uint32, id int, text string) {
		p, _ := syscall.UTF16PtrFromString(text)
		procAppendMenu.Call(m, uintptr(flags), uintptr(id), uintptr(unsafe.Pointer(p)))
	}
	statusFlags := uint32(mfString)
	if url == "" {
		statusFlags |= mfGrayed
	}
	item(statusFlags, cmdStatus, "Open status page")
	item(mfString, cmdLog, "Open log file")
	procAppendMenu.Call(m, mfSeparator, 0, 0)
	item(mfString, cmdQuit, "Quit node…")
	procSetMenuDefaultItem.Call(m, cmdStatus, 0)
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// Without this the menu stays open when the person clicks elsewhere.
	procSetForegroundWindow.Call(t.hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(m, tpmRightButton|tpmReturnCmd|tpmBottomAlign, uintptr(pt.X), uintptr(pt.Y), 0, t.hwnd, 0)
	procPostMessage.Call(t.hwnd, wmNull, 0, 0)
	switch cmd {
	case cmdStatus:
		t.openStatus()
	case cmdLog:
		shellOpen(t.logPath)
	case cmdQuit:
		if askYesNo("Quit the Actions Runner Scheduler node?",
			"This node then takes no new jobs until it starts again: at the next logon, or when you start "+
				"C:\\arsch\\arsch.exe.\n\nJobs that run now finish.") {
			t.quit()
		}
	}
}

func (t *winTray) openStatus() {
	t.mu.Lock()
	url := t.url
	t.mu.Unlock()
	if url != "" {
		shellOpen(url)
	}
}

// watch refreshes the tooltip every few seconds, on the icon's own thread.
func (t *winTray) watch() {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-t.done:
			return
		case <-tick.C:
			procPostMessage.Call(t.hwnd, wmTrayUpdate, 0, 0)
		}
	}
}

func (t *winTray) setURL(url string) {
	t.mu.Lock()
	t.url = url
	t.mu.Unlock()
}

func (t *winTray) setStatus(f func() manager.Status) {
	t.mu.Lock()
	t.status = f
	t.mu.Unlock()
	procPostMessage.Call(t.hwnd, wmTrayUpdate, 0, 0)
}

func (t *winTray) close() {
	procPostMessage.Call(t.hwnd, wmClose, 0, 0)
	select {
	case <-t.done:
	case <-time.After(5 * time.Second):
	}
}

func shellOpen(target string) {
	verb, _ := syscall.UTF16PtrFromString("open")
	p, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return
	}
	const swShowNormal = 1
	procShellExecute.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(p)), 0, 0, swShowNormal)
}

func askYesNo(title, text string) bool {
	return messageBox(title, text, mbYesNo|mbIconQuestion|mbDefButton2) == idYes
}

// showMessage tells the person something without a console to write it to.
func showMessage(title, text string, isError bool) {
	icon := uintptr(mbIconInfo)
	if isError {
		icon = mbIconError
	}
	messageBox(title, text, mbOK|icon)
}

func messageBox(title, text string, flags uintptr) uintptr {
	t, _ := syscall.UTF16PtrFromString(title)
	b, _ := syscall.UTF16PtrFromString(text)
	r, _, _ := procMessageBox.Call(0, uintptr(unsafe.Pointer(b)), uintptr(unsafe.Pointer(t)), flags|mbSetForeground|mbTopmost)
	return r
}

// ownConsole says whether this process has a console window that no other process shares: it was
// started from Explorer, its Startup file or an update, not from a terminal someone typed in.
func ownConsole() bool {
	if h, _, _ := procGetConsoleWindow.Call(); h == 0 {
		return false
	}
	var ids [2]uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&ids[0])), 2)
	return n == 1
}

// hasConsole says whether this process has a console window at all.
func hasConsole() bool {
	h, _, _ := procGetConsoleWindow.Call()
	return h != 0
}

// detach starts this program again with args, without a console (and so without a window that
// can be closed by accident); this process then ends.
func detach(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008 | syscall.CREATE_NEW_PROCESS_GROUP, HideWindow: true} // DETACHED_PROCESS
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
