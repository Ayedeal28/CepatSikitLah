package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

var (
	// ErrThreat is returned when the antivirus finds malware in a download.
	ErrThreat = errors.New("your antivirus found a threat in this download. Don't open it")
	// ErrChecksum is returned when a finished file doesn't match the SHA-256 the user gave.
	ErrChecksum = errors.New("the finished file doesn't match the SHA-256 you gave: it may be corrupted or tampered with. Don't open it; download it again")
	// ErrDisguised is returned when a program calls itself a document, picture, video...
	ErrDisguised = errors.New("this file pretends to be something else: it's really a program, which is a common virus trick")
	// ErrVanished is returned when the finished file disappears before it's marked done.
	ErrVanished = errors.New("the file disappeared right after downloading. Your antivirus probably removed it")
	// ErrBlocked is returned by Resume for a download a safety check stopped.
	ErrBlocked = errors.New("a safety check stopped this download. Press its warning button to decide what to do")
)

// blocks is true for errors that mean "this file may be dangerous", not "it didn't work".
func blocks(err error) bool {
	return errors.Is(err, ErrThreat) || errors.Is(err, ErrChecksum) || errors.Is(err, ErrDisguised) || errors.Is(err, ErrVanished)
}

// antivirusError is true when Windows refused to touch a file because the real-time
// antivirus caught it (ERROR_VIRUS_INFECTED, ERROR_VIRUS_DELETED).
func antivirusError(err error) bool {
	var errno syscall.Errno
	return runtime.GOOS == "windows" && errors.As(err, &errno) && (errno == 225 || errno == 226)
}

// programs can change the PC when opened; scripts are the ones people rarely mean to download.
var (
	programs = []string{".exe", ".msi", ".msix", ".appx", ".appinstaller", ".jar"}
	scripts  = []string{".bat", ".cmd", ".com", ".cpl", ".hta", ".js", ".jse", ".lnk", ".pif", ".ps1", ".reg", ".scr", ".vbe", ".vbs", ".wsf", ".wsh"}
	// harmless types are what a disguised program pretends to be.
	harmless = []string{".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".txt", ".rtf", ".csv", ".epub",
		".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".mp3", ".m4a", ".flac", ".wav", ".mp4", ".mkv", ".avi", ".mov", ".webm",
		".zip", ".rar", ".7z", ".iso", ".srt"}
)

func ext(name string) string { return strings.ToLower(filepath.Ext(name)) }

func isProgram(name string) bool {
	return slices.Contains(programs, ext(name)) || slices.Contains(scripts, ext(name))
}

// doubleExtension spots names like "invoice.pdf.exe", which Windows shows as "invoice.pdf".
func doubleExtension(name string) bool {
	inner := strings.TrimSpace(strings.TrimSuffix(name, filepath.Ext(name)))
	return isProgram(name) && slices.Contains(harmless, ext(inner))
}

// risks explains what could be dangerous about a download saved as name. sure is true when
// the user should confirm it in a separate popup, not just see a note in the dialog.
func risks(it *Item, name string) (warnings []string, sure bool) {
	if len(it.Programs) > 0 {
		return []string{"This torrent has programs in it (" + strings.Join(it.Programs, ", ") + "). They can change your PC when opened."}, true
	}
	if it.Kind != KindHTTP {
		return nil, false
	}
	if !isProgram(name) {
		name = it.Name // renaming a program doesn't make it safe
	}
	if !isProgram(name) {
		return nil, false
	}
	switch {
	case doubleExtension(name):
		warnings, sure = append(warnings, name+" is a program pretending to be another kind of file. This is a common virus trick."), true
	case slices.Contains(scripts, ext(name)):
		warnings, sure = append(warnings, name+" is a script or system file. Opening it can change your PC, and viruses often use this type."), true
	default:
		warnings = append(warnings, "This is a program. Only open it if you trust the website.")
	}
	if strings.HasPrefix(strings.ToLower(it.URL), "http://") {
		warnings, sure = append(warnings, "The link isn't encrypted (http), so someone on the network could swap the program for another one."), true
	}
	return warnings, sure
}

// RiskError is returned by Confirm when the user must first say they're sure.
type RiskError struct{ Risks []string }

func (e *RiskError) Error() string { return strings.Join(e.Risks, "\n") }

// afterDownload runs the safety checks on a finished download before it counts as done:
// the checksum (if the user gave one), disguised programs, and an antivirus scan.
func (m *Manager) afterDownload(ctx context.Context, it *Item, path string) error {
	m.mu.Lock()
	it.Fetched = true // so pausing during the checks doesn't download it all again
	want, skipScan, link := it.SHA256, m.settings.SkipScan, it.URL
	m.saveLocked()
	m.mu.Unlock()
	note := func(s string) { m.mu.Lock(); it.Note, it.Speed = s, 0; m.mu.Unlock() }
	defer note("")
	// Marked before the checks: a file they stop stays on disk and must carry the mark too.
	markFromInternet(path, link)

	if want != "" {
		if fi, err := os.Stat(path); err == nil && !fi.IsDir() {
			note("Checking the checksum...")
			got, err := fileSHA256(ctx, path)
			if err != nil {
				return err
			}
			if got != want {
				return ErrChecksum
			}
		}
	}
	scanned := false
	if !skipScan {
		note("Scanning for viruses...")
		var err error
		if scanned, err = scan(ctx, path); err != nil {
			return err
		}
	}
	if err := findDisguised(ctx, path); err != nil {
		return err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return ErrVanished
	}
	m.mu.Lock()
	it.Scanned = scanned
	m.mu.Unlock()
	return nil
}

// findDisguised looks for programs that carry a harmless extension (a "movie.mp4" that is
// really an .exe). For a torrent folder it checks every file.
func findDisguised(ctx context.Context, path string) error {
	return filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if antivirusError(err) {
				return ErrThreat
			}
			return nil // unreadable or gone: not ours to judge
		}
		if !d.Type().IsRegular() || !slices.Contains(harmless, ext(p)) {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			if antivirusError(err) {
				return ErrThreat
			}
			return nil
		}
		defer f.Close()
		head := make([]byte, 512)
		n, _ := io.ReadFull(f, head)
		// "MZ" starts every Windows program; the rest makes sure it isn't a text that begins so.
		if n > 64 && string(head[:2]) == "MZ" && http.DetectContentType(head[:n]) == "application/octet-stream" {
			return fmt.Errorf("%w (%s)", ErrDisguised, filepath.Base(p))
		}
		return nil
	})
}

// Unblock is the user's decision about a download a safety check stopped: keep the file
// anyway, or delete it and download it again. It never turns the antivirus off.
func (m *Manager) Unblock(id string, keep bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	it := m.find(id)
	if it == nil {
		return ErrNotFound
	}
	if !it.Blocked {
		return errors.New("no safety check is stopping this download")
	}
	if keep {
		if _, err := os.Stat(it.Path); it.Path == "" || err != nil {
			return errors.New("there is no file to keep: your antivirus removed it")
		}
		it.Status, it.Blocked, it.Unsafe, it.Error = Done, false, it.Error, ""
		it.Auth, it.header = "", nil
		m.saveLocked()
		return nil
	}
	if it.Kind != KindTorrent && it.Fetched && it.Path != "" {
		if err := os.Remove(it.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("can't delete the old file: %w", err)
		}
	}
	it.Status, it.Blocked, it.Fetched, it.Error, it.Done = Queued, false, false, "", 0
	it.retries, it.retryAt = 0, time.Time{}
	m.saveLocked()
	m.schedule()
	return nil
}

// fetched is true when an earlier run downloaded everything and only the checks are left.
func (m *Manager) fetched(it *Item) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if it.Fetched && it.Path != "" {
		if _, err := os.Stat(it.Path); err == nil {
			return it.Path, true
		}
	}
	it.Fetched = false
	return "", false
}

// FileHash returns a finished file's SHA-256, for looking it up on VirusTotal.
func (m *Manager) FileHash(ctx context.Context, id string) (string, error) {
	p, err := m.FinishedPath(id)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(p); err != nil || fi.IsDir() {
		return "", errors.New("only single files can be looked up, not folders")
	}
	return fileSHA256(ctx, p)
}
