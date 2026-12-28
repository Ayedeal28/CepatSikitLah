//go:build !windows

package engine

import (
	"net/http"
	"net/url"
)

// systemProxy uses the HTTP(S)_PROXY environment variables.
func systemProxy() func(*http.Request) (*url.URL, error) { return http.ProxyFromEnvironment }
