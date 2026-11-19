package engine

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// ErrBadProxy is returned for a proxy setting that isn't "", "system", "none" or a proxy URL.
var ErrBadProxy = errors.New(`proxy must be empty (use the system proxy), "none", or like http://host:8080 or socks5://host:1080`)

// ProxyFunc turns the proxy setting into a Transport.Proxy function:
// "" or "system" = the Windows/environment proxy, "none" = direct, otherwise a proxy URL.
func ProxyFunc(setting string) (func(*http.Request) (*url.URL, error), error) {
	switch strings.TrimSpace(setting) {
	case "", "system":
		return systemProxy(), nil
	case "none":
		return nil, nil
	}
	u, err := url.Parse(strings.TrimSpace(setting))
	if err != nil || u.Host == "" || u.Port() == "" {
		return nil, ErrBadProxy
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, ErrBadProxy
	}
	fixed := http.ProxyURL(u)
	return func(r *http.Request) (*url.URL, error) {
		if isLoopback(r.URL.Hostname()) {
			return nil, nil
		}
		return fixed(r)
	}, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// windowsProxy builds a proxy function from Windows' "Internet Settings" values:
// server is "host:port" or "http=host:port;https=host:port"; bypass is ";"-separated
// host patterns, where "<local>" means names without a dot.
func windowsProxy(server, bypass string) func(*http.Request) (*url.URL, error) {
	byScheme := map[string]string{}
	for _, part := range strings.Split(server, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if k, v, ok := strings.Cut(part, "="); ok {
			byScheme[strings.ToLower(k)] = v
		} else {
			byScheme["http"], byScheme["https"] = part, part
		}
	}
	var skip []string
	for _, b := range strings.Split(bypass, ";") {
		if b = strings.ToLower(strings.TrimSpace(b)); b != "" {
			skip = append(skip, b)
		}
	}
	return func(r *http.Request) (*url.URL, error) {
		host := strings.ToLower(r.URL.Hostname())
		if isLoopback(host) {
			return nil, nil
		}
		for _, b := range skip {
			if b == "<local>" && !strings.Contains(host, ".") {
				return nil, nil
			}
			if ok, _ := path.Match(b, host); ok {
				return nil, nil
			}
		}
		p := byScheme[r.URL.Scheme]
		if p == "" {
			return nil, nil
		}
		if !strings.Contains(p, "://") {
			p = "http://" + p
		}
		return url.Parse(p)
	}
}
