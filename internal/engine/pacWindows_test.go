//go:build windows

package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// A real PAC script, run by Windows' own engine.
func TestPACScript(t *testing.T) {
	pac := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		io.WriteString(w, `function FindProxyForURL(url, host) {
  if (host == "via-proxy.example") return "PROXY 10.1.2.3:8080; DIRECT";
  return "DIRECT";
}`)
	}))
	defer pac.Close()
	r, err := newPACResolver(false, pac.URL+"/proxy.pac")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("http://via-proxy.example/file.zip")
	p, err := r.resolve(u)
	if err == errNoPAC {
		t.Skip("WinHTTP auto-proxy service unavailable on this machine")
	}
	if err != nil || p == nil || p.Host != "10.1.2.3:8080" {
		t.Fatalf("via-proxy.example: got %v, %v", p, err)
	}
	u2, _ := url.Parse("https://direct.example/file.zip")
	if p, err := r.resolve(u2); err != nil || p != nil {
		t.Fatalf("direct.example: got %v, %v", p, err)
	}
	// Loopback never goes through a proxy, whatever the script says.
	req, _ := http.NewRequest("GET", "http://127.0.0.1:9/x", nil)
	if p, _ := pacProxy(r, nil)(req); p != nil {
		t.Fatalf("loopback proxied via %v", p)
	}
}
