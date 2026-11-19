// Package api is the JSON API used by the app window and the browser extension.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Ayedeal28/CepatSikitLah/internal/manager"
)

// Addr is where the browser extension finds the app. Loopback only: never reachable from the network.
const Addr = "127.0.0.1:52880"

const maxJSON = 64 << 10

// New returns the API routes. status adds app-level fields to /api/list for the window
// (for example a port error, an update notice, a copied link); it may be nil.
func New(m *manager.Manager, status func() map[string]any) *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]string{"app": "CepatSikitLah"})
	})

	mux.HandleFunc("GET /api/list", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{}
		if status != nil {
			out = status()
		}
		out["items"], out["settings"], out["waitingForSchedule"] = m.List(), m.Settings(), m.WaitingForSchedule()
		reply(w, out)
	})

	mux.HandleFunc("POST /api/torrent-files", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID   string `json:"id"`
			Skip []int  `json:"skip"`
		}
		if !decode(w, r, &req) {
			return
		}
		if err := m.SetTorrentFiles(req.ID, req.Skip); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, manager.ErrNotFound) {
				status = http.StatusNotFound
			}
			fail(w, status, err)
			return
		}
		reply(w, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /api/add", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL      string `json:"url"`
			Referrer string `json:"referrer"`
			Cookie   string `json:"cookie"`
			// Check asks the server first, so the extension only cancels the browser's
			// download when the app can really take it.
			Check bool `json:"check"`
		}
		if !decode(w, r, &req) {
			return
		}
		header := http.Header{}
		if req.Referrer != "" {
			if u, err := url.Parse(req.Referrer); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
				header.Set("Referer", req.Referrer)
			}
		}
		if req.Cookie != "" {
			if strings.ContainsAny(req.Cookie, "\r\n") || len(req.Cookie) > 16<<10 {
				fail(w, http.StatusBadRequest, errors.New("bad cookie"))
				return
			}
			header.Set("Cookie", req.Cookie)
		}
		if req.Check {
			if err := m.Check(r.Context(), req.URL, header); err != nil {
				fail(w, addStatus(err), err)
				return
			}
		}
		it, err := m.Add(req.URL, header)
		if err != nil {
			fail(w, addStatus(err), err)
			return
		}
		reply(w, it)
	})

	mux.HandleFunc("POST /api/add-torrent", func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, manager.MaxTorrentFile))
		if err != nil {
			fail(w, http.StatusRequestEntityTooLarge, errors.New(".torrent file is too big"))
			return
		}
		it, err := m.AddTorrentFile(data)
		if err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		reply(w, it)
	})

	byID := func(do func(req idRequest) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req idRequest
			if !decode(w, r, &req) {
				return
			}
			if err := do(req); err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, manager.ErrNotFound) {
					status = http.StatusNotFound
				}
				fail(w, status, err)
				return
			}
			reply(w, map[string]bool{"ok": true})
		}
	}
	mux.HandleFunc("POST /api/pause", byID(func(req idRequest) error { return m.Pause(req.ID) }))
	mux.HandleFunc("POST /api/resume", byID(func(req idRequest) error { return m.Resume(req.ID) }))
	mux.HandleFunc("POST /api/remove", byID(func(req idRequest) error { return m.Remove(req.ID, req.DeleteFiles) }))
	mux.HandleFunc("POST /api/open", byID(func(req idRequest) error {
		p, err := m.Path(req.ID)
		if err != nil {
			return err
		}
		if p == "" {
			p = m.Settings().Dir
		}
		return reveal(p)
	}))

	mux.HandleFunc("POST /api/settings", func(w http.ResponseWriter, r *http.Request) {
		var s manager.Settings
		if !decode(w, r, &s) {
			return
		}
		if err := m.SetSettings(s); err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		reply(w, m.Settings())
	})
	return mux
}

// addStatus is 409 for "already in the list" so the extension knows the app has it.
func addStatus(err error) int {
	if errors.Is(err, manager.ErrDuplicate) {
		return http.StatusConflict
	}
	return http.StatusBadRequest
}

type idRequest struct {
	ID          string `json:"id"`
	DeleteFiles bool   `json:"deleteFiles"`
}

// reveal opens the file manager at p. p comes from our own list, never from the request.
func reveal(p string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("explorer.exe", "/select,", filepath.Clean(p)).Start()
	case "darwin":
		return exec.Command("open", "-R", p).Start()
	default:
		return exec.Command("xdg-open", filepath.Dir(p)).Start()
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, errors.New("bad request body"))
		return false
	}
	return true
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

// Guard protects the loopback port from web pages. Any site you visit can make your
// browser send requests to 127.0.0.1, so we only accept requests that:
//   - are addressed to our exact host:port (blocks DNS-rebinding tricks),
//   - don't come from a web page origin (only browser extensions or local tools),
//   - carry the X-CSL header, which a web page can't add without a CORS preflight
//     that we never approve.
func Guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		switch {
		case r.Host != Addr:
			fail(w, http.StatusForbidden, errors.New("wrong host"))
		case origin != "" && !strings.HasPrefix(origin, "chrome-extension://") && !strings.HasPrefix(origin, "moz-extension://"):
			fail(w, http.StatusForbidden, errors.New("origin not allowed"))
		case r.Header.Get("X-CSL") != "1":
			fail(w, http.StatusForbidden, errors.New("missing X-CSL header"))
		default:
			next.ServeHTTP(w, r)
		}
	})
}
