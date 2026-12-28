//go:build windows

package main

import (
	"log"
	"os"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	getWindowLongPtr = user32.NewProc("GetWindowLongPtrW")
	setWindowLongPtr = user32.NewProc("SetWindowLongPtrW")
	callWindowProc   = user32.NewProc("CallWindowProcW")
	isWindowEnabled  = user32.NewProc("IsWindowEnabled")
	isWindowVisible  = user32.NewProc("IsWindowVisible")
	isIconic         = user32.NewProc("IsIconic")
	getFocus         = user32.NewProc("GetFocus")

	wailsWndProc atomic.Uintptr // the window's own message handler, which ours passes on to
)

const (
	wmSetFocus = 0x0007
	wmEnable   = 0x000A
)

// guardFocus stops a crash in the window library (Wails v2.17 with go-webview2 v1.0.22): it
// quits the whole app when it can't move the focus into the page. That happens when a file
// picker closes, because Windows gives our window the focus while it's still disabled by
// the picker. We hold that focus back until the window can take it.
func guardFocus() {
	var main windows.HWND
	find := windows.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
		var pid uint32
		windows.GetWindowThreadProcessId(h, &pid)
		class := make([]uint16, 64)
		if pid == uint32(os.Getpid()) {
			if n, _ := windows.GetClassName(h, &class[0], int32(len(class))); n > 0 && windows.UTF16ToString(class) == "wailsWindow" {
				main = h
				return 0
			}
		}
		return 1
	})
	windows.EnumWindows(find, unsafe.Pointer(nil)) // its error only says we stopped at a match
	if main == 0 {
		log.Print("focus guard: the main window wasn't found")
		return
	}
	const gwlpWndProc = ^uintptr(3) // GWLP_WNDPROC is -4
	old, _, err := getWindowLongPtr.Call(uintptr(main), gwlpWndProc)
	if old == 0 {
		log.Printf("focus guard: %v", err)
		return
	}
	wailsWndProc.Store(old)
	if prev, _, err := setWindowLongPtr.Call(uintptr(main), gwlpWndProc, windows.NewCallback(guardedWndProc)); prev == 0 {
		log.Printf("focus guard: %v", err)
	}
}

func guardedWndProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	pass := func(msg, wparam, lparam uintptr) uintptr {
		r, _, _ := callWindowProc.Call(wailsWndProc.Load(), hwnd, msg, wparam, lparam)
		return r
	}
	switch msg {
	case wmSetFocus:
		if !canFocus(hwnd) {
			return 0
		}
	case wmEnable:
		r := pass(msg, wparam, lparam)
		// The picker is gone. If we got the focus meanwhile, the page can have it now.
		if focused, _, _ := getFocus.Call(); wparam != 0 && focused == hwnd && canFocus(hwnd) {
			pass(wmSetFocus, 0, 0)
		}
		return r
	}
	return pass(msg, wparam, lparam)
}

func canFocus(hwnd uintptr) bool {
	enabled, _, _ := isWindowEnabled.Call(hwnd)
	visible, _, _ := isWindowVisible.Call(hwnd)
	minimized, _, _ := isIconic.Call(hwnd)
	return enabled != 0 && visible != 0 && minimized == 0
}
