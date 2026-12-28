//go:build windows

package main

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const runName = "CepatSikitLah"

// autostart reports whether the app starts with Windows (a per-user Run entry).
func autostart() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(runName)
	return err == nil
}

// setAutostart adds or removes the Run entry. It starts the app hidden in the tray.
func setAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue(runName); err != nil && err != registry.ErrNotExist {
			return err
		}
		return nil
	}
	return k.SetStringValue(runName, `"`+currentExe()+`" --hidden`)
}

// setAutostartPath points "start with Windows" at a specific .exe (the installed copy).
func setAutostartPath(exe string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(runName, `"`+exe+`" --hidden`)
}

// refreshAutostart keeps the Run entry pointing at this .exe if the user moved it.
func refreshAutostart() {
	if autostart() {
		setAutostart(true)
	}
}

var setSuspendState = windows.NewLazySystemDLL("powrprof.dll").NewProc("SetSuspendState")

// power puts the PC to sleep or shuts it down.
func power(action string) error {
	switch action {
	case "sleep":
		// SetSuspendState(hibernate=false, force=false, wakeupEventsDisabled=false)
		if r, _, err := setSuspendState.Call(0, 0, 0); r == 0 {
			return err
		}
		return nil
	case "shutdown":
		cmd := exec.Command("shutdown.exe", "/s", "/t", "0")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		return cmd.Run()
	}
	return nil
}
