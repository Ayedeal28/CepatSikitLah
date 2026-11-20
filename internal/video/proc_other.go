//go:build !windows

package video

import (
	"errors"
	"os/exec"
)

func hideWindow(*exec.Cmd) {}

func freshPathDirs() []string                { return nil }
func wingetPackageGlobs(exe string) []string { return nil }

// OpenInstaller: winget is Windows-only; elsewhere install yt-dlp with the system's package manager.
func OpenInstaller() error { return errors.New("install yt-dlp with your system's package manager") }

func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
