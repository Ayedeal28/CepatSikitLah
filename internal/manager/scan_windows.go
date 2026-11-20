package manager

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// ErrThreat is returned when Microsoft Defender finds malware in a finished download.
var ErrThreat = errors.New("Microsoft Defender found a threat in this download and quarantined it. Don't open it")

// scan checks a finished download with Microsoft Defender's command-line scanner. It
// returns ErrThreat when Defender finds something (Defender then removes it itself).
// No Defender (another antivirus took over) or a scanner hiccup: it just returns nil,
// since that antivirus scans new files on its own anyway.
func scan(ctx context.Context, path string) error {
	exe := filepath.Join(os.Getenv("ProgramFiles"), "Windows Defender", "MpCmdRun.exe")
	if _, err := os.Stat(exe); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-Scan", "-ScanType", "3", "-File", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 2 { // MpCmdRun: 2 = threat found
		return ErrThreat
	}
	return nil
}
