package engine

import (
	"net/http"
	"net/url"
	"testing"
)

func TestWindowsProxySettings(t *testing.T) {
	get := func(fn func(*http.Request) (*url.URL, error), u string) string {
		r, _ := http.NewRequest("GET", u, nil)
		p, _ := fn(r)
		if p == nil {
			return "direct"
		}
		return p.String()
	}
	single := windowsProxy("proxy.corp:8080", "*.intranet;<local>")
	for u, want := range map[string]string{
		"https://example.com/f":  "http://proxy.corp:8080",
		"http://files.intranet/": "direct",
		"http://printer/":        "direct", // <local>: no dot in the name
		"http://127.0.0.1/":      "direct",
	} {
		if got := get(single, u); got != want {
			t.Errorf("%s: got %s, want %s", u, got, want)
		}
	}
	split := windowsProxy("http=a:1;https=b:2", "")
	if got := get(split, "https://x.example/"); got != "http://b:2" {
		t.Errorf("https: %s", got)
	}
	if got := get(split, "http://x.example/"); got != "http://a:1" {
		t.Errorf("http: %s", got)
	}
}

func TestProxySettingValidation(t *testing.T) {
	for _, ok := range []string{"", "system", "none", "http://h:8080", "socks5://h:1080"} {
		if _, err := ProxyFunc(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"h:8080", "ftp://h:21", "http://nohost", "socks5://h"} {
		if _, err := ProxyFunc(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
