//go:build windows

package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The app installs itself per user (no admin): into %LOCALAPPDATA%\Programs, with a Start
// menu shortcut and an entry in Windows' "Installed apps" whose Uninstall runs us with
// --uninstall. The same .exe is the installer, the app and the uninstaller.

const uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\CepatSikitLah`

func installDir() string {
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "CepatSikitLah")
}

func startMenuShortcut() string {
	return filepath.Join(os.Getenv("APPDATA"), "Microsoft", "Windows", "Start Menu", "Programs", "CepatSikitLah.lnk")
}

func currentExe() string {
	exe, _ := os.Executable()
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	return exe
}

// installed reports whether this copy runs from the install folder.
func installed() bool {
	return strings.EqualFold(filepath.Dir(currentExe()), installDir())
}

// install copies this .exe into place, adds the shortcut and the uninstall entry, and
// returns the installed .exe's path.
func install() (string, error) {
	dir := installDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(dir, "CepatSikitLah.exe")
	if err := copyFile(currentExe(), target); err != nil {
		return "", fmt.Errorf("copying the app: %w", err)
	}
	if err := createShortcut(startMenuShortcut(), target, "Fast, lite download manager"); err != nil {
		return "", fmt.Errorf("Start menu shortcut: %w", err)
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallKey, registry.SET_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	size := uint32(0)
	if fi, err := os.Stat(target); err == nil {
		size = uint32(fi.Size() / 1024)
	}
	for name, v := range map[string]string{
		"DisplayName":     "CepatSikitLah Downloader",
		"DisplayIcon":     target + ",0",
		"DisplayVersion":  strings.TrimPrefix(version, "v"),
		"Publisher":       "CepatSikitLah",
		"InstallLocation": dir,
		"UninstallString": `"` + target + `" --uninstall`,
		"URLInfoAbout":    "https://github.com/Ayedeal28/CepatSikitLah",
	} {
		if err := k.SetStringValue(name, v); err != nil {
			return "", err
		}
	}
	k.SetDWordValue("NoModify", 1)
	k.SetDWordValue("NoRepair", 1)
	k.SetDWordValue("EstimatedSize", size)
	if autostart() {
		setAutostartPath(target) // keep "start with Windows" pointing at the installed copy
	}
	return target, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// createShortcut writes a .lnk with Windows' own Shell COM object.
func createShortcut(lnk, target, description string) error {
	runtime.LockOSThread() // COM objects belong to the thread that made them
	defer runtime.UnlockOSThread()
	if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err == nil {
		defer ole.CoUninitialize()
	}
	unk, err := oleutil.CreateObject("WScript.Shell")
	if err != nil {
		return err
	}
	defer unk.Release()
	shell, err := unk.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return err
	}
	defer shell.Release()
	v, err := oleutil.CallMethod(shell, "CreateShortcut", lnk)
	if err != nil {
		return err
	}
	sc := v.ToIDispatch()
	defer sc.Release()
	for prop, val := range map[string]string{
		"TargetPath": target, "WorkingDirectory": filepath.Dir(target),
		"IconLocation": target + ",0", "Description": description,
	} {
		if _, err := oleutil.PutProperty(sc, prop, val); err != nil {
			return err
		}
	}
	_, err = oleutil.CallMethod(sc, "Save")
	return err
}

// relaunch starts the installed copy, which waits for this one to quit first (the app
// allows only one running copy).
func relaunch(exe string) error {
	return exec.Command(exe, "--wait-pid", strconv.Itoa(os.Getpid())).Start()
}

// waitForPID blocks (up to 15s) until the given process has exited.
func waitForPID(pid int) {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return // already gone
	}
	defer windows.CloseHandle(h)
	windows.WaitForSingleObject(h, 15000)
}

func ask(text string, yesNo bool) bool {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString("CepatSikitLah Downloader")
	flags := uint32(windows.MB_ICONINFORMATION)
	if yesNo {
		flags = windows.MB_YESNO | windows.MB_ICONQUESTION
	}
	r, _ := windows.MessageBox(0, t, c, flags)
	return r == 6 // IDYES
}

// uninstall runs from Windows' "Installed apps" (our --uninstall).
func uninstall(dataDir string) {
	// The running app has the install folder's .exe open: ask to quit it first.
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:52880", time.Second); err == nil {
		conn.Close()
		ask("CepatSikitLah is still running. Quit it from the tray (right-click its icon, Quit), then uninstall again.", false)
		return
	}
	if !ask("Uninstall CepatSikitLah Downloader?\n\nYour downloaded files are kept.", true) {
		return
	}
	setAutostart(false)
	os.Remove(startMenuShortcut())
	registry.DeleteKey(registry.CURRENT_USER, uninstallKey)
	if ask("Also delete your download list and settings?", true) {
		os.RemoveAll(dataDir)
	}
	// A running .exe can't delete itself: a hidden helper removes the folder a moment
	// after we exit.
	dir := installDir()
	if strings.EqualFold(filepath.Dir(currentExe()), dir) {
		cmd := exec.Command("cmd", "/c", "ping -n 3 127.0.0.1 >nul & rmdir /s /q \""+dir+"\"")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		cmd.Start()
	}
	ask("CepatSikitLah Downloader was uninstalled.", false)
}
