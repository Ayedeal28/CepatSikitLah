//go:build windows

package manager

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// scan checks a finished download with Microsoft Defender; a variable so tests can replace it.
var scan = defenderScan

// defenderScan reports whether Defender really looked at the file, and ErrThreat when it
// found something (Defender then removes it itself). When another antivirus has taken over,
// Defender can't scan: that antivirus checks new files on its own as they're written.
func defenderScan(ctx context.Context, path string) (bool, error) {
	exe := filepath.Join(os.Getenv("ProgramFiles"), "Windows Defender", "MpCmdRun.exe")
	if _, err := os.Stat(exe); err != nil {
		return false, nil
	}
	timeout, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(timeout, exe, "-Scan", "-ScanType", "3", "-File", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	scanned, threat := defenderVerdict(out, err)
	if threat {
		return true, ErrThreat
	}
	if !scanned {
		log.Printf("Defender couldn't scan %s: %v: %s", path, err, bytes.TrimSpace(out))
	}
	return scanned, nil
}

// defenderVerdict reads MpCmdRun's answer. Exit code 2 means "threat found" but also "the
// scan failed"; only a failed scan prints an error code ("Failed with hr = 0x...").
func defenderVerdict(out []byte, err error) (scanned, threat bool) {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, false
	case errors.As(err, &exit) && exit.ExitCode() == 2 && !bytes.Contains(out, []byte("hr = 0x")):
		return true, true
	}
	return false, false
}
