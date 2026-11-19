package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayedeal28/CepatSikitLah/internal/manager"
)

func TestGuard(t *testing.T) {
	m, err := manager.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := Guard(New(m, nil))

	cases := []struct {
		name, host, origin string
		header             bool
		want               int
	}{
		{"extension", Addr, "chrome-extension://abc", true, 200},
		{"firefox extension", Addr, "moz-extension://abc", true, 200},
		{"local tool, no origin", Addr, "", true, 200},
		{"web page", Addr, "https://evil.example", true, 403},
		{"DNS rebinding", "evil.example:52880", "", true, 403},
		{"localhost alias", "localhost:52880", "", true, 403},
		{"missing header", Addr, "chrome-extension://abc", false, 403},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "http://"+c.host+"/api/list", nil)
		req.Host = c.host
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		if c.header {
			req.Header.Set("X-CSL", "1")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, rec.Code, c.want)
		}
	}
}

func TestAddValidation(t *testing.T) {
	m, err := manager.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := New(m, nil)
	for _, body := range []string{
		`{"url":"file:///etc/passwd"}`,
		`{"url":"https://x.example/a","cookie":"a=b\r\nX-Evil: 1"}`,
		`{"url":"https://x.example/a","unknown":1}`,
		`not json`,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/add", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", body, rec.Code)
		}
	}
	// The same link twice: 409, which the extension reads as "the app already has it".
	codes := []int{}
	for range 2 {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/add", strings.NewReader(`{"url":"https://dup.invalid/a.zip"}`)))
		codes = append(codes, rec.Code)
	}
	if codes[1] != http.StatusConflict {
		t.Errorf("duplicate add: got %v, want second to be 409", codes)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/pause", strings.NewReader(`{"id":"nope"}`)))
	if rec.Code != http.StatusNotFound {
		t.Errorf("pause unknown id: got %d, want 404", rec.Code)
	}
}
