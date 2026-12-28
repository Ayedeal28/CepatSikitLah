//go:build windows

package engine

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Automatic proxy configuration ("Use setup script" / "Automatically detect settings" in
// Windows proxy settings) is a JavaScript PAC file. Windows' WinHTTP already runs those, so
// we ask it which proxy to use per site instead of shipping a JavaScript engine.

var (
	winhttp            = windows.NewLazySystemDLL("winhttp.dll")
	procOpen           = winhttp.NewProc("WinHttpOpen")
	procGetIEConfig    = winhttp.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	procGetProxyForURL = winhttp.NewProc("WinHttpGetProxyForUrl")
	procGlobalFree     = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

// WINHTTP_CURRENT_USER_IE_PROXY_CONFIG
type ieProxyConfig struct {
	autoDetect    int32
	autoConfigURL *uint16
	proxy         *uint16
	proxyBypass   *uint16
}

// WINHTTP_AUTOPROXY_OPTIONS
type autoProxyOptions struct {
	flags           uint32
	autoDetectFlags uint32
	autoConfigURL   *uint16
	reserved        uintptr
	reservedDW      uint32
	autoLogon       int32
}

// WINHTTP_PROXY_INFO
type proxyInfo struct {
	accessType uint32
	proxy      *uint16
	bypass     *uint16
}

const (
	autoproxyAutoDetect = 0x1
	autoproxyConfigURL  = 0x2
	autoDetectDHCP      = 0x1
	autoDetectDNSA      = 0x2
	accessNamedProxy    = 3
	accessNoProxy       = 1
)

// takeString copies a WinHTTP-allocated string and frees it.
func takeString(p *uint16) string {
	if p == nil {
		return ""
	}
	s := windows.UTF16PtrToString(p)
	procGlobalFree.Call(uintptr(unsafe.Pointer(p)))
	return s
}

type ieSettings struct {
	autoDetect         bool
	configURL          string
	proxy, proxyBypass string
}

func currentIESettings() (ieSettings, error) {
	var c ieProxyConfig
	if r, _, err := procGetIEConfig.Call(uintptr(unsafe.Pointer(&c))); r == 0 {
		return ieSettings{}, err
	}
	return ieSettings{
		autoDetect:  c.autoDetect != 0,
		configURL:   takeString(c.autoConfigURL),
		proxy:       takeString(c.proxy),
		proxyBypass: takeString(c.proxyBypass),
	}, nil
}

// pacResolver asks WinHTTP's PAC engine for the proxy of each site, remembering answers
// for a few minutes so a download's many connections don't re-run the script.
type pacResolver struct {
	session uintptr
	opts    autoProxyOptions
	mu      sync.Mutex
	cache   map[string]pacAnswer
}

type pacAnswer struct {
	proxy *url.URL // nil = direct
	at    time.Time
}

const pacCacheFor = 5 * time.Minute

func newPACResolver(autoDetect bool, configURL string) (*pacResolver, error) {
	agent, _ := windows.UTF16PtrFromString("CepatSikitLah")
	s, _, err := procOpen.Call(uintptr(unsafe.Pointer(agent)), accessNoProxy, 0, 0, 0)
	if s == 0 {
		return nil, err
	}
	r := &pacResolver{session: s, cache: map[string]pacAnswer{}}
	if configURL != "" {
		r.opts.flags |= autoproxyConfigURL
		r.opts.autoConfigURL, _ = windows.UTF16PtrFromString(configURL)
	}
	if autoDetect {
		r.opts.flags |= autoproxyAutoDetect
		r.opts.autoDetectFlags = autoDetectDHCP | autoDetectDNSA
	}
	r.opts.autoLogon = 1 // company proxies often need the Windows login to fetch the script
	return r, nil
}

var errNoPAC = errors.New("proxy script gave no answer")

// resolve returns the proxy for u (nil = go direct), or errNoPAC when the script couldn't run.
func (r *pacResolver) resolve(u *url.URL) (*url.URL, error) {
	key := u.Scheme + "://" + u.Host
	r.mu.Lock()
	if a, ok := r.cache[key]; ok && time.Since(a.at) < pacCacheFor {
		r.mu.Unlock()
		return a.proxy, nil
	}
	r.mu.Unlock()

	target, err := windows.UTF16PtrFromString(u.String())
	if err != nil {
		return nil, err
	}
	var info proxyInfo
	if ok, _, _ := procGetProxyForURL.Call(r.session, uintptr(unsafe.Pointer(target)), uintptr(unsafe.Pointer(&r.opts)), uintptr(unsafe.Pointer(&info))); ok == 0 {
		return nil, errNoPAC
	}
	list, _ := takeString(info.proxy), takeString(info.bypass)
	var proxy *url.URL
	if info.accessType == accessNamedProxy && list != "" {
		// The answer can list several proxies ("a:8080;b:8080"); the first is the one to use.
		first := strings.TrimSpace(strings.FieldsFunc(list, func(c rune) bool { return c == ';' || c == ' ' })[0])
		if !strings.Contains(first, "://") {
			first = "http://" + first
		}
		if proxy, err = url.Parse(first); err != nil {
			return nil, errNoPAC
		}
	}
	r.mu.Lock()
	r.cache[key] = pacAnswer{proxy: proxy, at: time.Now()}
	r.mu.Unlock()
	return proxy, nil
}

// pacProxy wraps a resolver as a Transport.Proxy, falling back to fallback (the manual
// proxy, may be nil) when the script can't be reached.
func pacProxy(r *pacResolver, fallback func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		if isLoopback(req.URL.Hostname()) {
			return nil, nil
		}
		if p, err := r.resolve(req.URL); err == nil {
			return p, nil
		}
		if fallback != nil {
			return fallback(req)
		}
		return nil, nil
	}
}
