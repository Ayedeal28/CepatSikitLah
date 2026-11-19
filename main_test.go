package main

import "testing"

func TestDownloadable(t *testing.T) {
	for s, want := range map[string]bool{
		"https://example.com/file.zip":         true,
		"http://x.example/a/b/Movie.MKV?x=1":   true,
		"magnet:?xt=urn:btih:abc":              true,
		"https://example.com/":                 false,
		"https://example.com/page.html":        false,
		"just some text.zip":                   false,
		"file:///C:/secret.zip":                false,
		"https://example.com/a.zip\nsomething": false,
	} {
		if got := downloadable(s); got != want {
			t.Errorf("downloadable(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v1.0.1", "v1.0.0", true}, {"v1.10.0", "v1.9.9", true}, {"v1.0.0", "v1.0.0", false},
		{"v0.9.0", "v1.0.0", false}, {"v2.0.0", "1.9.0", true},
	} {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%s, %s) = %v", c.a, c.b, got)
		}
	}
}
