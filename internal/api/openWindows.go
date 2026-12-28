//go:build windows

package api

import "golang.org/x/sys/windows"

// openFile opens a downloaded file with its default program, as double-clicking it in
// Explorer would. ShellExecute takes the path as one value (no command shell), so odd
// file names can't inject commands. Windows' Mark of the Web makes SmartScreen check
// downloaded programs first.
func openFile(p string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	file, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}
