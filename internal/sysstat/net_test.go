package sysstat

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
)

func TestNetBytesCounts(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	rx1, tx1, err := NetBytes()
	if err != nil {
		t.Fatal(err)
	}
	if rx1 == 0 && tx1 == 0 {
		t.Skip("no network adapter is up on this machine")
	}
	// Counters never go backwards between two readings.
	rx2, tx2, err := NetBytes()
	if err != nil || rx2 < rx1 || tx2 < tx1 {
		t.Fatalf("counters went backwards: %d->%d, %d->%d (%v)", rx1, rx2, tx1, tx2, err)
	}
}

// Loopback traffic (this PC to itself) must not be counted as internet use.
func TestLoopbackNotCounted(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows only")
	}
	big := make([]byte, 50<<20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(big) }))
	defer srv.Close()
	if ip := net.ParseIP(srv.Listener.Addr().(*net.TCPAddr).IP.String()); !ip.IsLoopback() {
		t.Skip("test server isn't on loopback")
	}
	rx1, _, _ := NetBytes()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	rx2, _, _ := NetBytes()
	// Background traffic may add a little; 50 MB over loopback must not show up.
	if rx2-rx1 > 20<<20 {
		t.Fatalf("loopback counted: %d bytes", rx2-rx1)
	}
}
