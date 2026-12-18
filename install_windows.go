package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"github.com/coolcow/arsch/internal/runtime"
)

// osInstall installs a Windows node for the current user: HKCU and the user's Startup folder, so
// nothing needs administrator rights.
type osInstall struct{}

var (
	advapi32         = syscall.NewLazyDLL("advapi32.dll")
	regCreateKeyEx   = advapi32.NewProc("RegCreateKeyExW")
	regSetValueEx    = advapi32.NewProc("RegSetValueExW")
	regDeleteValue   = advapi32.NewProc("RegDeleteValueW")
	regDeleteTree    = advapi32.NewProc("RegDeleteTreeW")
	sendMessageTimeo = syscall.NewLazyDLL("user32.dll").NewProc("SendMessageTimeoutW")
)

const (
	hkeyCurrentUser = 0x80000001
	keyAllAccess    = 0xF003F
	regSZ           = 1
	regDWORD        = 4
	errFileNotFound = syscall.Errno(2)
	uninstallKey    = `Software\Microsoft\Windows\CurrentVersion\Uninstall\arsch`
	environmentKey  = `Environment`
)

func openKey(path string) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var h syscall.Handle
	if r, _, _ := regCreateKeyEx.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(p)), 0, 0, 0, keyAllAccess, 0,
		uintptr(unsafe.Pointer(&h)), 0); r != 0 {
		return 0, fmt.Errorf("registry %s: %w", path, syscall.Errno(r))
	}
	return h, nil
}

func setString(h syscall.Handle, name, value string) error {
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	v, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	if r, _, _ := regSetValueEx.Call(uintptr(h), uintptr(unsafe.Pointer(n)), 0, regSZ,
		uintptr(unsafe.Pointer(&v[0])), uintptr(len(v)*2)); r != 0 {
		return fmt.Errorf("registry value %s: %w", name, syscall.Errno(r))
	}
	return nil
}

func setDWORD(h syscall.Handle, name string, value uint32) error {
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	if r, _, _ := regSetValueEx.Call(uintptr(h), uintptr(unsafe.Pointer(n)), 0, regDWORD,
		uintptr(unsafe.Pointer(&value)), 4); r != 0 {
		return fmt.Errorf("registry value %s: %w", name, syscall.Errno(r))
	}
	return nil
}

func (osInstall) executable() (string, error) { return os.Executable() }

func (osInstall) startupDir() (string, error) {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		return "", errors.New("APPDATA is not set")
	}
	return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup"), nil
}

func (osInstall) userEnv(name string) string {
	var h syscall.Handle
	p, _ := syscall.UTF16PtrFromString(environmentKey)
	if syscall.RegOpenKeyEx(hkeyCurrentUser, p, 0, syscall.KEY_READ, &h) != nil {
		return ""
	}
	defer syscall.RegCloseKey(h)
	n, _ := syscall.UTF16PtrFromString(name)
	var typ, size uint32
	if syscall.RegQueryValueEx(h, n, nil, &typ, nil, &size) != nil || size == 0 {
		return ""
	}
	buf := make([]uint16, size/2+1)
	if syscall.RegQueryValueEx(h, n, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size) != nil {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

// setUserEnv keeps a variable for the user, as setx does but without the value in an argument
// list, and tells running programs (Explorer) so that windows started later get it.
func (osInstall) setUserEnv(name, value string) error {
	h, err := openKey(environmentKey)
	if err != nil {
		return err
	}
	defer syscall.RegCloseKey(h)
	if err := setString(h, name, value); err != nil {
		return err
	}
	broadcastEnvironment()
	return nil
}

func (osInstall) deleteUserEnv(name string) error {
	h, err := openKey(environmentKey)
	if err != nil {
		return err
	}
	defer syscall.RegCloseKey(h)
	n, _ := syscall.UTF16PtrFromString(name)
	if r, _, _ := regDeleteValue.Call(uintptr(h), uintptr(unsafe.Pointer(n))); r != 0 && syscall.Errno(r) != errFileNotFound {
		return fmt.Errorf("registry value %s: %w", name, syscall.Errno(r))
	}
	broadcastEnvironment()
	return nil
}

func broadcastEnvironment() {
	const hwndBroadcast, wmSettingChange, smtoAbortIfHung = 0xffff, 0x001A, 0x0002
	env, _ := syscall.UTF16PtrFromString("Environment")
	var result uintptr
	_, _, _ = sendMessageTimeo.Call(hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(env)), smtoAbortIfHung, 5000,
		uintptr(unsafe.Pointer(&result)))
}

func (osInstall) registerApp(e appEntry) error {
	h, err := openKey(uninstallKey)
	if err != nil {
		return err
	}
	defer syscall.RegCloseKey(h)
	for name, value := range map[string]string{"DisplayName": e.Name, "DisplayVersion": e.Version, "Publisher": e.Publisher,
		"URLInfoAbout": e.URL, "InstallLocation": e.Location, "DisplayIcon": e.Icon, "UninstallString": e.Uninstall} {
		if err := setString(h, name, value); err != nil {
			return err
		}
	}
	if err := setDWORD(h, "NoModify", 1); err != nil {
		return err
	}
	return setDWORD(h, "NoRepair", 1)
}

func (osInstall) unregisterApp() error {
	p, _ := syscall.UTF16PtrFromString(uninstallKey)
	if r, _, _ := regDeleteTree.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(p))); r != 0 && syscall.Errno(r) != errFileNotFound {
		return fmt.Errorf("registry %s: %w", uninstallKey, syscall.Errno(r))
	}
	return nil
}

// start runs the startup file in a console of its own, which it leaves at once; the node then
// starts itself again without a window (winnode.go).
func (osInstall) start(file string) error {
	cmd := exec.Command(os.Getenv("ComSpec"), "/d", "/c", file)
	if cmd.Path == "" || cmd.Err != nil {
		cmd = exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), "/d", "/c", file)
	}
	const createNewConsole = 0x00000010
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewConsole}
	return cmd.Run()
}

func (osInstall) alive(id runtime.ProcID) bool { return runtime.Alive(id) }

func (osInstall) runners(dir string) (int, error) {
	byClass, err := runtime.NewProcess(dir).Running(context.Background())
	if err != nil {
		return 0, err
	}
	n := 0
	for _, names := range byClass {
		n += len(names)
	}
	return n, nil
}

// removeAfterExit leaves the deletion to a hidden cmd.exe that waits a few seconds, by then this
// process (which may be the program to delete) has ended.
func (osInstall) removeAfterExit(dir string, files []string) error {
	var steps []string
	steps = append(steps, "ping -n 4 127.0.0.1 >nul")
	for _, f := range files {
		steps = append(steps, fmt.Sprintf(`del /f /q "%s"`, f))
	}
	steps = append(steps, fmt.Sprintf(`rmdir "%s" 2>nul`, dir))
	shell := os.Getenv("ComSpec")
	if shell == "" {
		shell = filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	}
	cmd := exec.Command(shell)
	// Not in dir: a working directory there would keep it from being removed.
	cmd.Dir = os.TempDir()
	// cmd.exe reads its own command line: pass it whole, so the quotes stay as written.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: fmt.Sprintf(`"%s" /d /c "%s"`, shell, strings.Join(steps, " & ")),
		CreationFlags: 0x08000000 | 0x00000008, HideWindow: true} // CREATE_NO_WINDOW | DETACHED_PROCESS
	return cmd.Start()
}

// spawn starts the helper of an update without a console: it outlives the node and its window.
func (osInstall) spawn(exe string, args []string, log string) error {
	out, err := os.Create(log) // the log of this update alone
	if err != nil {
		return err
	}
	defer out.Close()
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	cmd.Stdout, cmd.Stderr = out, out
	// DETACHED_PROCESS: no console, so the end of the node's window does not end it; a process
	// group of its own keeps Ctrl+C in that window from reaching it.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008 | syscall.CREATE_NEW_PROCESS_GROUP, HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// noEcho turns off the echo of the console that stdin reads, if it is one.
func (osInstall) noEcho() func() {
	const enableEchoInput = 0x0004
	h := syscall.Handle(os.Stdin.Fd())
	var mode uint32
	if syscall.GetConsoleMode(h, &mode) != nil {
		return func() {}
	}
	setConsoleMode := syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleMode")
	_, _, _ = setConsoleMode.Call(uintptr(h), uintptr(mode&^enableEchoInput))
	return func() { _, _, _ = setConsoleMode.Call(uintptr(h), uintptr(mode)) }
}
