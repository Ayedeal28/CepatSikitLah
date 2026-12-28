package manager

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fakeScan(t *testing.T, f func(context.Context, string) (bool, error)) {
	t.Helper()
	old := scan
	scan = f
	t.Cleanup(func() { scan = old })
}

func TestRisks(t *testing.T) {
	for _, c := range []struct {
		url, name string
		warn      bool
		sure      bool
	}{
		{"https://x.com/a.zip", "a.zip", false, false},
		{"https://x.com/setup.exe", "setup.exe", true, false},
		{"http://x.com/setup.exe", "setup.exe", true, true},
		{"https://x.com/i.exe", "invoice.pdf.exe", true, true},
		{"https://x.com/run.bat", "run.bat", true, true},
		{"https://x.com/v1.2.exe", "v1.2.exe", true, false},
	} {
		w, sure := risks(&Item{Kind: KindHTTP, URL: c.url, Name: c.name}, c.name)
		if (len(w) > 0) != c.warn || sure != c.sure {
			t.Errorf("%s as %s: warnings %q, sure %v", c.url, c.name, w, sure)
		}
	}
	// Renaming it in the dialog doesn't get around the question.
	if _, sure := risks(&Item{Kind: KindHTTP, URL: "https://x.com/run.bat", Name: "run.bat"}, "notes.txt"); !sure {
		t.Error("a renamed script wasn't questioned")
	}
}

func TestRiskyDownloadNeedsSure(t *testing.T) {
	m, _ := newTestManager(t)
	s := m.Settings()
	s.SkipAddDialog = true // even then, risky ones ask
	if err := m.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	it, err := m.Ask(srv.URL+"/run.bat", nil)
	if err != nil || it.Status != Pending {
		t.Fatalf("status %s, err %v; want pending", it.Status, err)
	}
	if len(m.List()[0].Warnings) == 0 {
		t.Error("the dialog got no warnings")
	}
	var risk *RiskError
	if err := m.Confirm(it.ID, Choice{}); !errors.As(err, &risk) {
		t.Fatalf("not sure: got %v", err)
	}
	if m.List()[0].Status != Pending {
		t.Fatal("it left the dialog without a yes")
	}
	if err := m.Confirm(it.ID, Choice{Sure: true}); err != nil {
		t.Fatal(err)
	}
}

func TestThreatBlocksUntilUserDecides(t *testing.T) {
	fakeScan(t, func(context.Context, string) (bool, error) { return true, ErrThreat })
	m, _ := newTestManager(t)
	srv := fileServer([]byte("pretend virus"))
	defer srv.Close()
	it, _ := m.Add(srv.URL+"/bad.bin", nil)
	got := waitFor(t, m, it.ID, Failed)
	if !got.Blocked || !strings.Contains(got.Error, "threat") {
		t.Fatalf("blocked=%v error=%q", got.Blocked, got.Error)
	}
	if err := m.Resume(it.ID); !errors.Is(err, ErrBlocked) {
		t.Errorf("Resume: %v", err)
	}
	m.ResumeAll()
	if s := m.List()[0].Status; s != Failed {
		t.Fatalf("Start all restarted a blocked download: %s", s)
	}
	if err := m.Unblock(it.ID, true); err != nil {
		t.Fatal(err)
	}
	if got = m.List()[0]; got.Status != Done || got.Unsafe == "" || got.Blocked {
		t.Fatalf("kept: %+v", got)
	}

	// The antivirus deleted it: nothing to keep, but it can be downloaded again.
	fakeScan(t, func(_ context.Context, p string) (bool, error) { os.Remove(p); return true, ErrThreat })
	it, _ = m.Add(srv.URL+"/gone.bin", nil)
	waitFor(t, m, it.ID, Failed)
	if err := m.Unblock(it.ID, true); err == nil {
		t.Error("kept a file that doesn't exist")
	}
	fakeScan(t, func(context.Context, string) (bool, error) { return true, nil })
	if err := m.Unblock(it.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := waitFor(t, m, it.ID, Done); !got.Scanned || filepath.Base(got.Path) != "gone.bin" {
		t.Fatalf("downloaded again: %+v", got)
	}
}

func TestDisguisedProgramBlocked(t *testing.T) {
	fakeScan(t, func(context.Context, string) (bool, error) { return true, nil })
	exe := append([]byte("MZ\x90\x00\x03\x00\x00\x00"), make([]byte, 1000)...)
	m, _ := newTestManager(t)
	srv := fileServer(exe)
	defer srv.Close()
	it, _ := m.Ask(srv.URL+"/movie", nil)
	m.Confirm(it.ID, Choice{Name: "movie.mp4", Start: true})
	if got := waitFor(t, m, it.ID, Failed); !got.Blocked || !strings.Contains(got.Error, "movie.mp4") {
		t.Fatalf("blocked=%v error=%q", got.Blocked, got.Error)
	}
	// The same bytes under an honest name are fine.
	it, _ = m.Add(srv.URL+"/tool.exe", nil)
	m.Confirm(it.ID, Choice{Sure: true, Start: true})
	waitFor(t, m, it.ID, Done)
}

func TestVanishedFileBlocked(t *testing.T) {
	fakeScan(t, func(_ context.Context, p string) (bool, error) { os.Remove(p); return true, nil })
	m, _ := newTestManager(t)
	srv := fileServer([]byte("x"))
	defer srv.Close()
	it, _ := m.Add(srv.URL+"/v.bin", nil)
	if got := waitFor(t, m, it.ID, Failed); !got.Blocked || !strings.Contains(got.Error, "disappeared") {
		t.Fatalf("blocked=%v error=%q", got.Blocked, got.Error)
	}
}

// Pausing while the finished file is being scanned must not download it all again.
func TestPauseDuringScanKeepsFile(t *testing.T) {
	scanning := make(chan struct{}, 1)
	fakeScan(t, func(ctx context.Context, _ string) (bool, error) {
		scanning <- struct{}{}
		<-ctx.Done()
		return false, ctx.Err()
	})
	m, dl := newTestManager(t)
	var hits atomic.Int32
	files := fileServer([]byte("only once"))
	defer files.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		files.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	it, _ := m.Add(srv.URL+"/once.bin", nil)
	select {
	case <-scanning:
	case <-time.After(10 * time.Second):
		t.Fatal("never scanned")
	}
	m.Pause(it.ID)
	before := hits.Load()
	fakeScan(t, func(context.Context, string) (bool, error) { return true, nil })
	m.Resume(it.ID)
	waitFor(t, m, it.ID, Done)
	if n := hits.Load(); n != before {
		t.Errorf("resuming asked the server %d more times", n-before)
	}
	if left, _ := filepath.Glob(filepath.Join(dl, "*")); len(left) != 1 {
		t.Errorf("files: %v", left)
	}
}
