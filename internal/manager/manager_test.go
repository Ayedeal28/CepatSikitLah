package manager

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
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

func TestMarkOfTheWeb(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	m, _ := newTestManager(t)
	srv := fileServer([]byte("MZ fake program"))
	defer srv.Close()
	it, _ := m.Add(srv.URL+"/setup.exe", nil)
	got := waitFor(t, m, it.ID, Done)
	zone, err := os.ReadFile(got.Path + ":Zone.Identifier")
	if err != nil {
		t.Fatalf("no Mark of the Web: %v", err)
	}
	if !strings.Contains(string(zone), "ZoneId=3") || !strings.Contains(string(zone), "HostUrl="+srv.URL) {
		t.Fatalf("zone = %q", zone)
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
	if _, err := m.Add("https://no-such-host.invalid/file.iso", nil); err != nil {
		t.Fatal(err)
	}
	// Offline looks like "can't find the server", so it waits for an automatic retry.
	want := "Can't find the server no-such-host.invalid. Check the link and your internet. Retrying automatically (1 of 5)..."
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if l := m.List(); len(l) == 1 && l[0].Error != "" {
			if l[0].Error != want || l[0].Status != Queued {
				t.Fatalf("got %s %q", l[0].Status, l[0].Error)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no error shown")
}

func TestScheduleWindow(t *testing.T) {
	at := func(hm string) time.Time { tm, _ := time.Parse("15:04", hm); return tm }
	night := Settings{Schedule: true, From: "23:00", To: "07:00"}
	day := Settings{Schedule: true, From: "09:00", To: "17:00"}
	for _, c := range []struct {
		s    Settings
		now  string
		want bool
	}{
		{night, "23:30", true}, {night, "03:00", true}, {night, "07:00", false}, {night, "12:00", false},
		{day, "09:00", true}, {day, "16:59", true}, {day, "17:00", false}, {day, "08:00", false},
		{Settings{}, "12:00", true},
	} {
		if got := c.s.inWindow(at(c.now)); got != c.want {
			t.Errorf("%s-%s at %s: got %v", c.s.From, c.s.To, c.now, got)
		}
	}
}

func TestScheduleHoldsAndReleases(t *testing.T) {
	m, dir := newTestManager(t)
	srv := fileServer(bytes.Repeat([]byte("z"), 1000))
	defer srv.Close()
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	m.mu.Lock()
	m.now = func() time.Time { return clock }
	m.mu.Unlock()
	if err := m.SetSettings(Settings{Dir: dir, Connections: 2, MaxActive: 2, Schedule: true, From: "01:00", To: "07:00"}); err != nil {
		t.Fatal(err)
	}
	it, _ := m.Add(srv.URL+"/a.bin", nil)
	time.Sleep(200 * time.Millisecond)
	if got := m.List()[0].Status; got != Queued {
		t.Fatalf("outside the window, status = %s, want queued", got)
	}
	m.mu.Lock()
	clock = time.Date(2026, 1, 2, 2, 0, 0, 0, time.Local) // 02:00, inside
	m.mu.Unlock()
	m.checkSchedule()
	waitFor(t, m, it.ID, Done)
}

func TestSettingsDefaultsSurviveOldFile(t *testing.T) {
	dataDir := t.TempDir()
	// A settings file from before the speed limit and schedule existed.
	os.WriteFile(filepath.Join(dataDir, "settings.json"), []byte(`{"dir":"C:\\x","connections":4,"maxActive":2}`), 0o644)
	m, err := New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := m.Settings()
	if s.Connections != 4 || s.SpeedLimitKB != 0 || s.Schedule || s.From != "01:00" {
		t.Fatalf("got %+v", s)
	}
}

func TestDuplicateRejected(t *testing.T) {
	m, _ := newTestManager(t)
	m.mu.Lock()
	m.closed = true // don't start downloads; this test is only about the list
	m.mu.Unlock()
	if _, err := m.Add("https://x.example/a.zip", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Add("https://x.example/a.zip", nil); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second add: want ErrDuplicate, got %v", err)
	}
}

func TestCheckRefusesWebPages(t *testing.T) {
	m, _ := newTestManager(t)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<html>login</html>"))
	}))
	defer page.Close()
	file := fileServer([]byte("data"))
	defer file.Close()
	if err := m.Check(context.Background(), page.URL+"/get.zip", nil); err == nil {
		t.Error("a login page passed the check")
	}
	if err := m.Check(context.Background(), file.URL+"/f.bin", nil); err != nil {
		t.Errorf("a real file failed the check: %v", err)
	}
}

func TestRecreatesDeletedFolder(t *testing.T) {
	m, dir := newTestManager(t)
	srv := fileServer([]byte("hello"))
	defer srv.Close()
	os.RemoveAll(dir)
	it, _ := m.Add(srv.URL+"/a.txt", nil)
	got := waitFor(t, m, it.ID, Done)
	if b, _ := os.ReadFile(got.Path); string(b) != "hello" {
		t.Fatal("not downloaded into the recreated folder")
	}
}

func TestDiskFullMessage(t *testing.T) {
	for _, errno := range []syscall.Errno{112, 39} {
		err := &os.PathError{Op: "write", Path: "x", Err: errno}
		if got := friendly(err); !strings.Contains(got, "disk is full") {
			t.Errorf("errno %d: %q", errno, got)
		}
	}
}

// Hammering pause/resume (a double click) must never start two runs of one download.
func TestQuickPauseResume(t *testing.T) {
	m, _ := newTestManager(t)
	data := bytes.Repeat([]byte("q"), 2<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Millisecond)
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	it, err := m.Add(srv.URL+"/q.bin", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 40 {
		m.Pause(it.ID)
		m.Resume(it.ID)
	}
	got := waitFor(t, m, it.ID, Done)
	if b, _ := os.ReadFile(got.Path); !bytes.Equal(b, data) {
		t.Fatal("content wrong after rapid pause/resume")
	}
}

func TestAutoRetry(t *testing.T) {
	old := retryDelay
	retryDelay = func(int) time.Duration { return 20 * time.Millisecond }
	defer func() { retryDelay = old }()
	m, _ := newTestManager(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomicAdd(&calls) <= 2 {
			http.Error(w, "busy", http.StatusServiceUnavailable) // first two tries: server busy
			return
		}
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader([]byte("finally")))
	}))
	defer srv.Close()
	it, _ := m.Add(srv.URL+"/r.txt", nil)
	got := waitFor(t, m, it.ID, Done)
	if b, _ := os.ReadFile(got.Path); string(b) != "finally" {
		t.Fatal("not downloaded after retries")
	}
}

func TestNoRetryForPermanentErrors(t *testing.T) {
	m, _ := newTestManager(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	it, _ := m.Add(srv.URL+"/gone.zip", nil)
	got := waitFor(t, m, it.ID, Failed)
	if !strings.Contains(got.Error, "isn't on the server anymore") {
		t.Fatalf("error = %q", got.Error)
	}
}

func TestDuplicateTorrent(t *testing.T) {
	m, _ := newTestManager(t)
	m.mu.Lock()
	m.closed = true // list only; don't start the torrent client
	m.mu.Unlock()
	f := filepath.Join(t.TempDir(), "x.bin")
	os.WriteFile(f, bytes.Repeat([]byte("t"), 50_000), 0o644)
	info := metainfo.Info{PieceLength: 16 << 10}
	if err := info.BuildFromFilePath(f); err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{}
	mi.InfoBytes, _ = bencode.Marshal(info)
	var buf bytes.Buffer
	mi.Write(&buf)

	if _, err := m.AddTorrentFile(buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.AddTorrentFile(buf.Bytes()); !errors.Is(err, ErrDuplicate) {
		t.Errorf("same .torrent twice: got %v", err)
	}
	if _, err := m.Add("magnet:?xt=urn:btih:"+mi.HashInfoBytes().HexString(), nil); !errors.Is(err, ErrDuplicate) {
		t.Errorf("magnet for the same torrent: got %v", err)
	}
}

func atomicAdd(p *int32) int32 { return atomic.AddInt32(p, 1) }

func TestBadSettingsRejected(t *testing.T) {
	m, _ := newTestManager(t)
	for _, s := range []Settings{
		{Dir: "relative/path", Connections: 8, MaxActive: 3},
		{Dir: t.TempDir(), Connections: 0, MaxActive: 3},
		{Dir: t.TempDir(), Connections: 8, MaxActive: 99},
		{Dir: t.TempDir(), Connections: 8, MaxActive: 3, SpeedLimitKB: -1},
		{Dir: t.TempDir(), Connections: 8, MaxActive: 3, SeedRatio: -1},
		{Dir: t.TempDir(), Connections: 8, MaxActive: 3, SeedRatio: 101},
		{Dir: t.TempDir(), Connections: 8, MaxActive: 3, Schedule: true, From: "25:00", To: "07:00"},
		{Dir: t.TempDir(), Connections: 8, MaxActive: 3, Schedule: true, From: "07:00", To: "07:00"},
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
