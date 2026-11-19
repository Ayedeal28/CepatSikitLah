package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func testData(size int) []byte {
	data := make([]byte, size)
	rand.Read(data)
	return data
}

func serve(data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.bin", time.Time{}, bytes.NewReader(data))
	}
}

func check(t *testing.T, out string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("downloaded bytes differ from source")
	}
	for _, leftover := range []string{out + ".part", out + ".state.json"} {
		if _, err := os.Stat(leftover); err == nil {
			t.Errorf("%s left behind", leftover)
		}
	}
}

func dl(t *testing.T, srv *httptest.Server, out string, n int) error {
	return Download(context.Background(), srv.Client(), Options{URL: srv.URL, Path: out, Connections: n})
}

func TestParallel(t *testing.T) {
	data := testData(1<<20 + 123) // odd size so the last chunk is uneven
	srv := httptest.NewServer(serve(data))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "f.bin")
	if err := dl(t, srv, out, 4); err != nil {
		t.Fatal(err)
	}
	check(t, out, data)
}

func TestResume(t *testing.T) {
	data := testData(1<<20 + 123)
	var mu sync.Mutex
	var ranges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ranges = append(ranges, r.Header.Get("Range"))
		mu.Unlock()
		serve(data)(w, r)
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "f.bin")

	// Fake an interrupted run: each chunk half done, those bytes already on disk.
	st := newState(srv.URL, int64(len(data)), "", 4)
	part := make([]byte, len(data))
	for _, c := range st.Chunks {
		c.Done = (c.End - c.Start + 1) / 2
		copy(part[c.Start:c.Start+c.Done], data[c.Start:c.Start+c.Done])
	}
	if err := os.WriteFile(out+".part", part, 0o644); err != nil {
		t.Fatal(err)
	}
	j := &job{st: st}
	if err := j.save(out + ".state.json"); err != nil {
		t.Fatal(err)
	}

	if err := dl(t, srv, out, 4); err != nil {
		t.Fatal(err)
	}
	check(t, out, data)
	for _, r := range ranges[1:] {
		for _, c := range st.Chunks {
			if strings.HasPrefix(r, "bytes="+strconv.FormatInt(c.Start, 10)+"-") {
				t.Errorf("re-downloaded chunk from its start: %s", r)
			}
		}
	}
}

func TestFileChangedRestartsFromZero(t *testing.T) {
	data := testData(1 << 20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v2"`)
		serve(data)(w, r)
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "f.bin")
	// Saved progress from an older version of the file: its bytes must not be kept.
	st := newState(srv.URL, int64(len(data)), `"v1"`, 2)
	st.Chunks[0].Done = 1000
	os.WriteFile(out+".part", make([]byte, len(data)), 0o644)
	(&job{st: st}).save(out + ".state.json")

	if err := dl(t, srv, out, 2); err != nil {
		t.Fatal(err)
	}
	check(t, out, data)
}

func TestNoRangeSupport(t *testing.T) {
	data := testData(300_000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(data) // ignores Range, always 200
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "f.bin")
	if err := dl(t, srv, out, 4); err != nil {
		t.Fatal(err)
	}
	check(t, out, data)
}

func TestStalledConnectionRetries(t *testing.T) {
	old := idleTimeout
	idleTimeout = 200 * time.Millisecond
	defer func() { idleTimeout = old }()

	data := testData(1 << 20)
	var stalled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The first real chunk request sends a little data, then goes silent.
		if r.Header.Get("Range") != "bytes=0-0" && stalled.CompareAndSwap(false, true) {
			var a, b int
			fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &a, &b)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, len(data)))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[a : a+1000])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		serve(data)(w, r)
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "f.bin")
	if err := dl(t, srv, out, 4); err != nil {
		t.Fatal(err)
	}
	if !stalled.Load() {
		t.Fatal("stall was never triggered")
	}
	check(t, out, data)
}

// One slow range must not hold up the end: idle connections take over half of it.
func TestSlowRangeGetsSplit(t *testing.T) {
	data := testData(8 << 20)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Range") == fmt.Sprintf("bytes=0-%d", len(data)/2-1) {
			// The first half is served slowly, 64 KiB at a time.
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)/2-1, len(data)))
			w.WriteHeader(http.StatusPartialContent)
			for off := 0; off < len(data)/2; off += 64 << 10 {
				if _, err := w.Write(data[off : off+64<<10]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				time.Sleep(20 * time.Millisecond)
			}
			return
		}
		serve(data)(w, r)
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "f.bin")
	start := time.Now()
	if err := dl(t, srv, out, 2); err != nil {
		t.Fatal(err)
	}
	check(t, out, data)
	// Unsplit, the slow half alone takes 64 writes x 20ms = 1.28s.
	if requests.Load() <= 3 {
		t.Fatalf("expected the slow range to be split, got only %d requests", requests.Load())
	}
	if d := time.Since(start); d > 1200*time.Millisecond {
		t.Errorf("took %v; splitting should beat the slow connection", d)
	}
}

func TestSpeedLimit(t *testing.T) {
	data := testData(1 << 20)
	srv := httptest.NewServer(serve(data))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "f.bin")
	lim := rate.NewLimiter(512<<10, LimiterBurst) // 512 KiB/s
	start := time.Now()
	err := Download(context.Background(), srv.Client(), Options{URL: srv.URL, Path: out, Connections: 4, Limiter: lim})
	if err != nil {
		t.Fatal(err)
	}
	check(t, out, data)
	// 1 MiB at 512 KiB/s, minus the first burst: about 1.75s. Unlimited it's milliseconds.
	if d := time.Since(start); d < 1500*time.Millisecond {
		t.Fatalf("finished in %v; limit not applied", d)
	}
}

func TestUnexpectedStatusFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusForbidden)
	}))
	defer srv.Close()
	err := dl(t, srv, filepath.Join(t.TempDir(), "f.bin"), 2)
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("want a 403 error, got %v", err)
	}
}

func TestProbeNameFromHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="..\..\evil.exe"`)
		io.WriteString(w, "x")
	}))
	defer srv.Close()
	info, err := Probe(context.Background(), srv.Client(), srv.URL+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(info.Name, `/\`) || strings.HasPrefix(info.Name, ".") {
		t.Fatalf("unsafe name %q", info.Name)
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{
		"movie.mp4":        "movie.mp4",
		"../../etc/passwd": "_.._etc_passwd",
		`C:\Windows\x.dll`: "C__Windows_x.dll",
		"..":               "download",
		"":                 "download",
		"CON.txt":          "_CON.txt",
		"a:b?.zip":         "a_b_.zip",
		" trailing. ":      "trailing",
	} {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
	if long := SafeName(strings.Repeat("a", 300) + ".zip"); len(long) > 200 || !strings.HasSuffix(long, ".zip") {
		t.Errorf("long name not trimmed well: %d chars", len(long))
	}
}
