package manager

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// A download that needs a login keeps its cookie across a restart, encrypted on disk,
// and the cookie is deleted once the download is done.
func TestLoginSurvivesRestartEncrypted(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("DPAPI is Windows only")
	}
	var mu sync.Mutex
	open := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "session=s3cret" {
			http.Error(w, "log in first", http.StatusForbidden)
			return
		}
		mu.Lock()
		ok := open
		mu.Unlock()
		if !ok {
			http.Error(w, "busy", http.StatusServiceUnavailable) // keep it unfinished for now
			return
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader([]byte("members only")))
	}))
	defer srv.Close()

	dataDir, dir := t.TempDir(), t.TempDir()
	m, _ := New(dataDir)
	m.SetSettings(Settings{Dir: dir, Connections: 2, MaxActive: 1})
	it, err := m.Add(srv.URL+"/secret.txt", http.Header{"Cookie": {"session=s3cret"}})
	if err != nil {
		t.Fatal(err)
	}
	m.Pause(it.ID)
	m.Close()

	raw, _ := os.ReadFile(filepath.Join(dataDir, "downloads.json"))
	if strings.Contains(string(raw), "s3cret") {
		t.Fatal("cookie written to disk in plain text")
	}
	if !strings.Contains(string(raw), `"auth"`) {
		t.Fatal("cookie not saved at all")
	}

	mu.Lock()
	open = true
	mu.Unlock()
	m2, _ := New(dataDir) // restart: the cookie must come back
	defer m2.Close()
	m2.Resume(it.ID)
	got := waitFor(t, m2, it.ID, Done)
	if b, _ := os.ReadFile(got.Path); string(b) != "members only" {
		t.Fatalf("content %q", b)
	}
	m2.Close()
	raw, _ = os.ReadFile(filepath.Join(dataDir, "downloads.json"))
	if strings.Contains(string(raw), `"auth"`) {
		t.Fatal("cookie kept after the download finished")
	}
}

// Opening the app must not start downloads by itself unless the setting says so.
func TestNothingStartsOnOpenByDefault(t *testing.T) {
	dataDir := t.TempDir()
	os.WriteFile(filepath.Join(dataDir, "settings.json"), []byte(`{"dir":"`+strings.ReplaceAll(t.TempDir(), `\`, `\\`)+`","connections":2,"maxActive":3}`), 0o644)
	os.WriteFile(filepath.Join(dataDir, "downloads.json"), []byte(`[
	 {"id":"a","kind":"http","url":"https://x.invalid/a.zip","status":"downloading"},
	 {"id":"b","kind":"http","url":"https://x.invalid/b.zip","status":"queued"}]`), 0o644)
	m, err := New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, it := range m.List() {
		if it.Status != Paused {
			t.Errorf("%s is %s after opening; want paused", it.ID, it.Status)
		}
	}
}

func TestResumeOnStartSetting(t *testing.T) {
	dataDir := t.TempDir()
	os.WriteFile(filepath.Join(dataDir, "settings.json"), []byte(`{"dir":"`+strings.ReplaceAll(t.TempDir(), `\`, `\\`)+`","connections":2,"maxActive":3,"resumeOnStart":true}`), 0o644)
	os.WriteFile(filepath.Join(dataDir, "downloads.json"), []byte(`[
	 {"id":"a","kind":"http","url":"https://x.invalid/a.zip","status":"downloading"},
	 {"id":"p","kind":"http","url":"https://x.invalid/p.zip","status":"paused"}]`), 0o644)
	m, err := New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, it := range m.List() {
		switch {
		case it.ID == "a" && it.Status == Paused:
			t.Error("with the setting on, an unfinished download should continue")
		case it.ID == "p" && it.Status != Paused:
			t.Error("a download the user paused must stay paused")
		}
	}
}

func TestBulkActions(t *testing.T) {
	m, _ := newTestManager(t)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(bytes.Repeat([]byte("z"), 4<<20)))
	}))
	defer slow.Close()
	quick := fileServer([]byte("done"))
	defer quick.Close()
	done, _ := m.Add(quick.URL+"/done.txt", nil)
	waitFor(t, m, done.ID, Done)
	s := m.Settings()
	s.SpeedLimitKB = 512 // keep the slow ones running long enough to pause
	m.SetSettings(s)
	a, _ := m.Add(slow.URL+"/a.bin", nil)
	b, _ := m.Add(slow.URL+"/b.bin", nil)

	m.PauseAll()
	waitFor(t, m, a.ID, Paused)
	waitFor(t, m, b.ID, Paused)
	m.ResumeAll()
	for _, it := range m.List() {
		if it.ID != done.ID && it.Status == Paused {
			t.Fatalf("%s still paused after Start all", it.Name)
		}
	}
	if err := m.RemoveAll(true); err != nil { // clear finished
		t.Fatal(err)
	}
	if len(m.List()) != 2 {
		t.Fatalf("clear finished left %d items, want 2", len(m.List()))
	}
	if b, _ := os.ReadFile(filepath.Join(m.Settings().Dir, "done.txt")); string(b) != "done" {
		t.Fatal("clearing the list deleted a finished file")
	}
	if err := m.RemoveAll(false); err != nil {
		t.Fatal(err)
	}
	if len(m.List()) != 0 {
		t.Fatal("remove all left items")
	}
}

func TestCategories(t *testing.T) {
	m, dir := newTestManager(t)
	s := m.Settings()
	s.Categories = true
	if err := m.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	srv := fileServer([]byte("video bytes"))
	defer srv.Close()
	for name, want := range map[string]string{"clip.MP4": "Video", "song.mp3": "Music", "notes.xyz": ""} {
		it, _ := m.Add(srv.URL+"/"+name, nil)
		got := waitFor(t, m, it.ID, Done)
		if wantPath := filepath.Join(dir, want, name); got.Path != wantPath {
			t.Errorf("%s saved at %s, want %s", name, got.Path, wantPath)
		}
	}
}

func TestScheduleDays(t *testing.T) {
	// 2026-01-05 is a Monday.
	mon2am := time.Date(2026, 1, 5, 2, 0, 0, 0, time.Local)
	mon11pm := time.Date(2026, 1, 5, 23, 30, 0, 0, time.Local)
	weekdayNights := Settings{Schedule: true, From: "23:00", To: "07:00", Days: []int{1, 2, 3, 4, 5}}
	// Monday 02:00 belongs to Sunday night's window, and Sunday isn't ticked.
	if weekdayNights.inWindow(mon2am) {
		t.Error("Mon 02:00 should belong to Sunday night (off)")
	}
	if !weekdayNights.inWindow(mon11pm) {
		t.Error("Mon 23:30 should be on")
	}
	if !weekdayNights.inWindow(mon2am.AddDate(0, 0, 1)) { // Tuesday 02:00 = Monday night
		t.Error("Tue 02:00 should be on")
	}
}

func TestExpandBatch(t *testing.T) {
	got, err := ExpandBatch("https://x.example/img[08-10]_[a-b].jpg")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"https://x.example/img08_a.jpg", "https://x.example/img08_b.jpg",
		"https://x.example/img09_a.jpg", "https://x.example/img09_b.jpg",
		"https://x.example/img10_a.jpg", "https://x.example/img10_b.jpg",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v", got)
	}
	if got, _ := ExpandBatch("http://[::1]:8080/f[1-3].bin"); len(got) != 3 || got[0] != "http://[::1]:8080/f1.bin" {
		t.Errorf("IPv6 host broke it: %v", got)
	}
	for _, bad := range []string{"https://x.example/plain.zip", "https://x.example/f[5-1].bin",
		"https://x.example/f[1-5000].bin", "https://x.example/[1-100]/[1-100].bin"} {
		if _, err := ExpandBatch(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// An expired link gets a fresh one and the download continues instead of starting over.
func TestRefreshContinues(t *testing.T) {
	m, _ := newTestManager(t)
	data := bytes.Repeat([]byte("0123456789"), 400_000) // 4 MB
	var gate sync.Mutex
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}))
	defer slow.Close()
	var ranges []string
	fresh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gate.Lock()
		ranges = append(ranges, r.Header.Get("Range"))
		gate.Unlock()
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}))
	defer fresh.Close()

	s := m.Settings()
	s.SpeedLimitKB = 1024 // slow enough to pause halfway
	m.SetSettings(s)
	it, _ := m.Add(slow.URL+"/big.bin", nil)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if l := m.List(); l[0].Done > 500_000 {
			break
		}
	}
	m.Pause(it.ID)
	waitFor(t, m, it.ID, Paused)
	s.SpeedLimitKB = 0
	m.SetSettings(s)

	if err := m.Refresh(context.Background(), it.ID, fresh.URL+"/big.bin"); err != nil {
		t.Fatal(err)
	}
	got := waitFor(t, m, it.ID, Done)
	if b, _ := os.ReadFile(got.Path); !bytes.Equal(b, data) {
		t.Fatal("content wrong after refresh")
	}
	gate.Lock()
	defer gate.Unlock()
	for _, r := range ranges { // besides 1-byte size checks, nothing should restart at byte 0
		if r != "bytes=0-0" && strings.HasPrefix(r, "bytes=0-") {
			t.Fatalf("started over after refresh: %v", ranges)
		}
	}
}

func TestRefreshRejectsDifferentFile(t *testing.T) {
	m, _ := newTestManager(t)
	a := fileServer(bytes.Repeat([]byte("a"), 2<<20))
	defer a.Close()
	b := fileServer([]byte("totally different, and smaller"))
	defer b.Close()
	m.mu.Lock()
	m.items = append(m.items, &Item{ID: "x", Kind: KindHTTP, URL: a.URL + "/f", Path: filepath.Join(m.settings.Dir, "f"), Size: 2 << 20, Status: Paused})
	m.mu.Unlock()
	err := m.Refresh(context.Background(), "x", b.URL+"/f")
	if err == nil || !strings.Contains(err.Error(), "different file") {
		t.Fatalf("got %v", err)
	}
}

func TestAfterAllDone(t *testing.T) {
	old := powerDelay
	powerDelay = 50 * time.Millisecond
	defer func() { powerDelay = old }()
	m, _ := newTestManager(t)
	done := make(chan string, 1)
	m.OnPower = func(a string) error { done <- a; return nil }
	srv := fileServer([]byte("x"))
	defer srv.Close()

	if err := m.SetAfterAll("shutdown"); err != nil {
		t.Fatal(err)
	}
	m.Add(srv.URL+"/a.txt", nil)
	select {
	case a := <-done:
		if a != "shutdown" {
			t.Fatalf("ran %q", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown never triggered")
	}
	if a, _ := m.Power(); a != "" {
		t.Errorf("after-all should reset after running, still %q", a)
	}
}

func TestAfterAllCancel(t *testing.T) {
	old := powerDelay
	powerDelay = 300 * time.Millisecond
	defer func() { powerDelay = old }()
	m, _ := newTestManager(t)
	fired := make(chan string, 1)
	m.OnPower = func(a string) error { fired <- a; return nil }
	srv := fileServer([]byte("x"))
	defer srv.Close()
	m.SetAfterAll("sleep")
	it, _ := m.Add(srv.URL+"/a.txt", nil)
	waitFor(t, m, it.ID, Done)
	time.Sleep(50 * time.Millisecond) // countdown running
	m.SetAfterAll("")                 // the Cancel button
	select {
	case a := <-fired:
		t.Fatalf("%s ran after cancel", a)
	case <-time.After(600 * time.Millisecond):
	}
}

func TestOnFinishedCalled(t *testing.T) {
	m, _ := newTestManager(t)
	got := make(chan Item, 1)
	m.OnFinished = func(it Item) { got <- it }
	srv := fileServer([]byte("x"))
	defer srv.Close()
	m.Add(srv.URL+"/n.txt", nil)
	select {
	case it := <-got:
		if it.Status != Done || it.Name != "n.txt" {
			t.Fatalf("got %+v", it)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not called")
	}
}

func TestProxyUsed(t *testing.T) {
	m, _ := newTestManager(t)
	var seen []string
	var mu sync.Mutex
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String()) // a proxy gets the full target link
		mu.Unlock()
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader([]byte("via proxy")))
	}))
	defer proxy.Close()
	s := m.Settings()
	s.Proxy = proxy.URL
	if err := m.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	it, _ := m.Add("http://only-through-proxy.invalid/p.txt", nil)
	got := waitFor(t, m, it.ID, Done)
	if b, _ := os.ReadFile(got.Path); string(b) != "via proxy" {
		t.Fatalf("content %q", b)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 || !strings.Contains(seen[0], "only-through-proxy.invalid") {
		t.Fatalf("proxy saw %v", seen)
	}
	s.Proxy = "ftp://nope"
	if err := m.SetSettings(s); err == nil {
		t.Error("accepted an ftp proxy")
	}
}
