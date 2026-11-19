package engine

import (
	"net/http"
	"net/url"
	"os"

	"golang.org/x/sys/windows/registry"
)

// systemProxy uses HTTP(S)_PROXY if set, else the proxy from Windows settings
// (Settings > Network > Proxy), which Go doesn't read on its own.
// shortcut: automatic proxy scripts (PAC, "Use setup script") aren't supported; add if asked.
func systemProxy() func(*http.Request) (*url.URL, error) {
	if os.Getenv("HTTPS_PROXY") != "" || os.Getenv("HTTP_PROXY") != "" ||
		os.Getenv("https_proxy") != "" || os.Getenv("http_proxy") != "" {
		return http.ProxyFromEnvironment
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	if on, _, err := k.GetIntegerValue("ProxyEnable"); err != nil || on == 0 {
		return nil
	}
	server, _, err := k.GetStringValue("ProxyServer")
	if err != nil || server == "" {
		return nil
	}
	bypass, _, _ := k.GetStringValue("ProxyOverride")
	return windowsProxy(server, bypass)
}
