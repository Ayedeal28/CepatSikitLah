//go:build windows

package video

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

// freshPathDirs is the PATH as Windows has it saved right now (system + user). Tools
// installed after the app started (yt-dlp, ffmpeg, Deno via winget) are only on this one,
// not on the PATH the app inherited when it started.
func freshPathDirs() []string {
	var dirs []string
	read := func(root registry.Key, key string) {
		k, err := registry.OpenKey(root, key, registry.QUERY_VALUE)
		if err != nil {
			return
		}
		defer k.Close()
		v, _, err := k.GetStringValue("Path")
		if err != nil {
			return
		}
		for _, d := range strings.Split(v, ";") {
			if d = strings.TrimSpace(os.ExpandEnv(strings.ReplaceAll(d, "%", "$"))); d != "" {
				dirs = append(dirs, d)
			}
		}
	}
	read(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`)
	read(registry.CURRENT_USER, `Environment`)
	return dirs
}

// wingetPackageGlobs are where winget unpacks portable tools, as a last resort.
func wingetPackageGlobs(exe string) []string {
	base := filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "WinGet", "Packages")
	return []string{
		filepath.Join(base, "*", exe),
		filepath.Join(base, "*", "*", "bin", exe),
	}
}

const createNoWindow = 0x08000000

// hideWindow keeps yt-dlp (a console program) from flashing a black window.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// OpenInstaller opens a console window that installs yt-dlp and ffmpeg with winget,
// Windows' official package manager. The user sees every prompt and can cancel it.
func OpenInstaller() error {
	cmd := exec.Command("cmd", "/c", "start", "Install video tools for CepatSikitLah", "cmd", "/k",
		"echo Installing yt-dlp and ffmpeg with winget... & winget install -e --id yt-dlp.yt-dlp & winget install -e --id Gyan.FFmpeg & echo. & echo Done. You can close this window and go back to CepatSikitLah.")
	return cmd.Start()
}

// killTree stops yt-dlp and anything it started (ffmpeg), so pausing really stops.
func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	hideWindow(kill)
	if err := kill.Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
