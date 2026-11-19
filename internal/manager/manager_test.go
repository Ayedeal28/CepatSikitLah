package manager

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dl := t.TempDir()
	m, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetSettings(Settings{Dir: dl, Connections: 4, MaxActive: 2}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m, dl
}

func waitFor(t *testing.T, m *Manager, id string, want Status) Item {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, it := range m.List() {
			if it.ID == id && it.Status == want {
				return it
			}
			if it.ID == id && it.Status == Failed && want != Failed {
				t.Fatalf("download failed: %s", it.Error)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", want)
	return Item{}
}

func fileServer(data []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}))
}

func TestDownloadsAndNeverOverwrites(t *testing.T) {
	m, dir := newTestManager(t)
	data := bytes.Repeat([]byte("cepat"), 100_000)
	srv := fileServer(data)
	defer srv.Close()
	existing := filepath.Join(dir, "file.bin")
	os.WriteFile(existing, []byte("mine, don't touch"), 0o644)

	it, err := m.Add(srv.URL+"/file.bin", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := waitFor(t, m, it.ID, Done)
	if got.Path != filepath.Join(dir, "file (1).bin") {
		t.Fatalf("path = %s, want the (1) name", got.Path)
	}
	if b, _ := os.ReadFile(got.Path); !bytes.Equal(b, data) {
		t.Fatal("downloaded content is wrong")
	}
	if b, _ := os.ReadFile(existing); string(b) != "mine, don't touch" {
		t.Fatal("existing file was overwritten")
	}

	if err := m.Remove(it.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(got.Path); !os.IsNotExist(err) {
		t.Fatal("file not deleted")
	}
	if len(m.List()) != 0 {
		t.Fatal("item still listed")
	}
}

func TestRejectsBadLinks(t *testing.T) {
	m, _ := newTestManager(t)
	for _, link := range []string{"file:///C:/Windows/win.ini", "javascript:alert(1)", "ftp://x/y", "http://", "magnet:?xt=bogus"} {
		if _, err := m.Add(link, nil); err == nil {
			t.Errorf("accepted %q", link)
		}
	}
	if _, err := m.AddTorrentFile([]byte("not a torrent")); err == nil {
		t.Error("accepted a bad .torrent file")
	}
}

func TestPauseResumeAndRestart(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 4<<20)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer slow.Close()

	dataDir, dir := t.TempDir(), t.TempDir()
	m, err := New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	m.SetSettings(Settings{Dir: dir, Connections: 2, MaxActive: 1})
	it, _ := m.Add(slow.URL+"/big.bin", nil)
	if err := m.Pause(it.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, it.ID, Paused)
	m.Close()

	// Restart: the paused item and settings come back.
	m2, err := New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if s := m2.Settings(); s.Dir != dir || s.MaxActive != 1 {
		t.Fatalf("settings not restored: %+v", s)
	}
	waitFor(t, m2, it.ID, Paused)
	m2.Resume(it.ID)
	got := waitFor(t, m2, it.ID, Done)
	if b, _ := os.ReadFile(got.Path); !bytes.Equal(b, data) {
		t.Fatal("content wrong after resume")
	}
}

func TestFriendlyErrors(t *testing.T) {
	m, _ := newTestManager(t)
	it, err := m.Add("https://no-such-host.invalid/file.iso", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := waitFor(t, m, it.ID, Failed)
	if got.Error != "Can't find the server no-such-host.invalid. Check the link and your internet." {
		t.Fatalf("error = %q", got.Error)
	}
}

func TestBadSettingsRejected(t *testing.T) {
	m, _ := newTestManager(t)
	for _, s := range []Settings{
		{Dir: "relative/path", Connections: 8, MaxActive: 3},
		{Dir: t.TempDir(), Connections: 0, MaxActive: 3},
		{Dir: t.TempDir(), Connections: 8, MaxActive: 99},
	} {
		if err := m.SetSettings(s); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}

func TestDeleteRefusesOutsideDownloadFolder(t *testing.T) {
	m, _ := newTestManager(t)
	outside := filepath.Join(t.TempDir(), "important.txt")
	os.WriteFile(outside, []byte("keep"), 0o644)
	m.mu.Lock()
	m.items = append(m.items, &Item{ID: "x", Kind: KindHTTP, Path: outside, Status: Done})
	m.mu.Unlock()
	if err := m.Remove("x", true); err == nil {
		t.Fatal("expected refusal")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("file outside the download folder was deleted")
	}
}
