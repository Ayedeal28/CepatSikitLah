//go:build windows

package engine

import (
	"log"
	"net/http"
	"net/url"
	"os"

	"golang.org/x/sys/windows/registry"
)

// systemProxy uses HTTP(S)_PROXY if set, else the proxy from Windows settings
// (Settings > Network > Proxy), which Go doesn't read on its own: a manual proxy, or an
// automatic setup script / auto-detect, which WinHTTP evaluates for us.
func systemProxy() func(*http.Request) (*url.URL, error) {
	if os.Getenv("HTTPS_PROXY") != "" || os.Getenv("HTTP_PROXY") != "" ||
		os.Getenv("https_proxy") != "" || os.Getenv("http_proxy") != "" {
		return http.ProxyFromEnvironment
	}
	ie, err := currentIESettings()
	if err != nil {
		return registryProxy() // WinHTTP unavailable: read the manual setting directly
	}
	var manual func(*http.Request) (*url.URL, error)
	if ie.proxy != "" {
		manual = windowsProxy(ie.proxy, ie.proxyBypass)
	}
	if ie.autoDetect || ie.configURL != "" {
		r, err := newPACResolver(ie.autoDetect, ie.configURL)
		if err == nil {
			return pacProxy(r, manual)
		}
		log.Printf("proxy script unavailable: %v", err)
	}
	return manual
}

func registryProxy() func(*http.Request) (*url.URL, error) {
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
