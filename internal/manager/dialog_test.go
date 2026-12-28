package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Ask waits as pending (nothing downloads) until Confirm; Confirm applies name and folder.
func TestAskThenConfirm(t *testing.T) {
	m, _ := newTestManager(t)
	srv := fileServer([]byte("hello dialog"))
	defer srv.Close()
	it, err := m.Ask(srv.URL+"/server-name.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	got := m.List()[0]
	if got.Status != Pending {
		t.Fatalf("status %s, want pending", got.Status)
	}
	if got.Name != "server-name.txt" {
		t.Errorf("dialog name %q, want the server's name", got.Name)
	}
	other := t.TempDir()
	if err := m.Confirm(it.ID, Choice{Name: "my name.txt", Dir: other, Start: true}); err != nil {
		t.Fatal(err)
	}
	done := waitFor(t, m, it.ID, Done)
	if done.Path != filepath.Join(other, "my name.txt") {
		t.Fatalf("saved at %s", done.Path)
	}
	if err := m.Confirm(it.ID, Choice{Start: true}); err == nil {
		t.Error("confirming twice should fail")
	}
}

func TestDownloadLater(t *testing.T) {
	m, _ := newTestManager(t)
	srv := fileServer([]byte("later"))
	defer srv.Close()
	it, _ := m.Ask(srv.URL+"/l.txt", nil)
	m.Confirm(it.ID, Choice{Start: false})
	time.Sleep(200 * time.Millisecond)
	if s := m.List()[0].Status; s != Paused {
		t.Fatalf("Download later: status %s, want paused", s)
	}
}

func TestDialogSkippedWhenTurnedOff(t *testing.T) {
	m, _ := newTestManager(t)
	s := m.Settings()
	s.SkipAddDialog = true
	m.SetSettings(s)
	srv := fileServer([]byte("x"))
	defer srv.Close()
	it, _ := m.Ask(srv.URL+"/x.txt", nil)
	waitFor(t, m, it.ID, Done)
}

func TestConfirmValidation(t *testing.T) {
	m, _ := newTestManager(t)
	m.mu.Lock()
	m.items = append(m.items, &Item{ID: "p", Kind: KindHTTP, URL: "https://x.invalid/a", Status: Pending, Name: "a"})
	m.mu.Unlock()
	for _, c := range []Choice{
		{SHA256: "not-a-hash"},
		{LimitKB: -5},
		{Dir: "relative\\folder"},
	} {
		if err := m.Confirm("p", c); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	if err := m.Confirm("p", Choice{Name: `..\..\evil.exe`}); err != nil {
		t.Fatal(err)
	}
	// "..\..\evil.exe" becomes a plain name like "_.._evil.exe": still inside the folder.
	if p := m.List()[0].Path; filepath.Dir(p) != m.Settings().Dir || strings.ContainsAny(filepath.Base(p), `\/`) {
		t.Fatalf("a hostile name escaped the folder: %s", p)
	}
}

func TestChecksum(t *testing.T) {
	data := []byte("checked content")
	sum := sha256.Sum256(data)
	good := hex.EncodeToString(sum[:])
	for _, c := range []struct {
		name, sha string
		want      Status
	}{{"match", good, Done}, {"mismatch", strings.Repeat("0", 64), Failed}} {
		t.Run(c.name, func(t *testing.T) {
			m, _ := newTestManager(t)
			srv := fileServer(data)
			defer srv.Close()
			it, _ := m.Ask(srv.URL+"/c.bin", nil)
			if err := m.Confirm(it.ID, Choice{SHA256: strings.ToUpper(c.sha), Start: true}); err != nil {
				t.Fatal(err)
			}
			got := waitFor(t, m, it.ID, c.want)
			if c.want == Failed && !strings.Contains(got.Error, "doesn't match") {
				t.Fatalf("error %q", got.Error)
			}
		})
	}
}

func TestPerDownloadLimit(t *testing.T) {
	m, _ := newTestManager(t)
	srv := fileServer(bytes.Repeat([]byte("l"), 1<<20))
	defer srv.Close()
	it, _ := m.Ask(srv.URL+"/l.bin", nil)
	start := time.Now()
	m.Confirm(it.ID, Choice{LimitKB: 400, Start: true})
	waitFor(t, m, it.ID, Done)
	// 1 MiB at 400 KiB/s (minus one 256 KiB burst) takes about 2s; unlimited, milliseconds.
	if d := time.Since(start); d < 1500*time.Millisecond {
		t.Fatalf("finished in %v: the per-download limit wasn't applied", d)
	}
}

func TestVideoLinksBecomeVideos(t *testing.T) {
	m, _ := newTestManager(t)
	m.mu.Lock()
	m.closed = true // list only: don't start yt-dlp
	m.mu.Unlock()
	it, err := m.Add("https://www.youtube.com/watch?v=dQw4w9WgXcQ", nil)
	if err != nil {
		t.Fatal(err)
	}
	if it.Kind != KindVideo {
		t.Fatalf("kind %s, want video", it.Kind)
	}
	if err := m.Check(context.Background(), "https://youtu.be/abc", nil); err != nil {
		t.Errorf("a video page must pass the extension's check, got %v", err)
	}
}

func TestDefenderScanCleanFile(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("ProgramFiles"), "Windows Defender", "MpCmdRun.exe")); err != nil {
		t.Skip("Microsoft Defender isn't on this machine")
	}
	p := filepath.Join(t.TempDir(), "clean.txt")
	os.WriteFile(p, []byte("just some text"), 0o644)
	if _, err := scan(context.Background(), p); err != nil {
		t.Fatalf("a clean file: %v", err)
	}
	// Defender fails with the same exit code as "threat found"; that must not blame the file.
	if scanned, err := scan(context.Background(), p+".missing"); scanned || err != nil {
		t.Fatalf("a scan that failed: scanned=%v err=%v", scanned, err)
	}
}
