//go:build !windows

package api

import (
	"os/exec"
	"runtime"
)

// openFile opens a downloaded file with its default program. The path is one argument
// (no shell), so odd file names can't inject commands.
func openFile(p string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", p).Start()
	}
	return exec.Command("xdg-open", p).Start()
}
