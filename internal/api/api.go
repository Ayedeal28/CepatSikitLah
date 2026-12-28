// Package api is the JSON API used by the app window and the browser extension.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/Ayedeal28/CepatSikitLah/internal/engine"
	"github.com/Ayedeal28/CepatSikitLah/internal/manager"
	"github.com/Ayedeal28/CepatSikitLah/internal/sysstat"
	"github.com/Ayedeal28/CepatSikitLah/internal/video"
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
		action, at := m.Power()
		power := map[string]any{"action": action}
		if !at.IsZero() {
			power["seconds"] = int(time.Until(at).Seconds())
		}
		out["power"] = power
		reply(w, out)
	})

	// Numbers for the window's graphs. Counters are totals since start; the window turns
	// two readings into speeds. Window-only, like everything except ping and add.
	mux.HandleFunc("GET /api/stats", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{}
		if rx, tx, err := sysstat.NetBytes(); err == nil {
			out["netRx"], out["netTx"] = rx, tx
		}
		if free, err := engine.FreeSpace(m.Settings().Dir); err == nil {
			out["diskFree"] = free
		}
		out["torrentUp"], out["peers"] = m.TorrentStats()
		reply(w, out)
	})

	mux.HandleFunc("POST /api/refresh", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		}
		if !decode(w, r, &req) {
			return
		}
		if err := m.Refresh(r.Context(), req.ID, req.URL); err != nil {
			fail(w, addStatus(err), err)
			return
		}
		reply(w, map[string]bool{"ok": true})
	})

	// The download dialog's answer for a pending download.
	mux.HandleFunc("POST /api/confirm", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID string `json:"id"`
			manager.Choice
		}
		if !decode(w, r, &req) {
			return
		}
		if err := m.Confirm(req.ID, req.Choice); err != nil {
			status := http.StatusBadRequest
			var risk *manager.RiskError
			if errors.Is(err, manager.ErrNotFound) {
				status = http.StatusNotFound
			} else if errors.As(err, &risk) {
				status = http.StatusPreconditionRequired // the window asks "are you sure?"
			}
			fail(w, status, err)
			return
		}
		reply(w, map[string]bool{"ok": true})
	})

	// Video tools: is yt-dlp (and ffmpeg, for best quality) there?
	mux.HandleFunc("GET /api/video-tools", func(w http.ResponseWriter, r *http.Request) {
		exe, err := video.Find(m.Settings().YtDlp)
		reply(w, map[string]any{"ytdlp": exe, "found": err == nil, "ffmpeg": err == nil && video.HasFFmpeg(exe)})
	})
	// Opens a console that installs yt-dlp and ffmpeg with Windows' own package manager
	// (winget), so the user sees and answers its prompts. Nothing installs silently.
	mux.HandleFunc("POST /api/video-install", func(w http.ResponseWriter, r *http.Request) {
		if err := video.OpenInstaller(); err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		reply(w, map[string]bool{"ok": true})
	})

	// Bulk actions from the queue header. Window-only, like everything except ping and add.
	mux.HandleFunc("POST /api/all", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action string `json:"action"`
		}
		if !decode(w, r, &req) {
			return
		}
		var err error
		switch req.Action {
		case "pause":
			m.PauseAll()
		case "resume":
			m.ResumeAll()
		case "clear-finished":
			err = m.RemoveAll(true)
		case "remove-all":
			err = m.RemoveAll(false)
		default:
			fail(w, http.StatusBadRequest, errors.New("unknown action"))
			return
		}
		if err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		reply(w, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /api/after", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action string `json:"action"`
		}
		if !decode(w, r, &req) {
			return
		}
		if err := m.SetAfterAll(req.Action); err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		reply(w, map[string]bool{"ok": true})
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
			// Batch expands a pattern like photo[001-100].jpg into many downloads.
			Batch bool `json:"batch"`
			// Quiet adds without the download dialog (used by "import links from a file").
			Quiet bool `json:"quiet"`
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
		if req.Batch {
			links, err := manager.ExpandBatch(strings.TrimSpace(req.URL))
			if err != nil {
				fail(w, http.StatusBadRequest, err)
				return
			}
			added, skipped := 0, 0
			for _, l := range links {
				if _, err := m.Add(l, header); err != nil {
					skipped++ // usually "already in your list"
				} else {
					added++
				}
			}
			reply(w, map[string]int{"added": added, "skipped": skipped})
			return
		}
		if req.Check {
			if err := m.Check(r.Context(), req.URL, header); err != nil {
				fail(w, addStatus(err), err)
				return
			}
		}
		add := m.Ask
		if req.Quiet {
			add = m.Add
		}
		it, err := add(req.URL, header)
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
		it, err := m.AskTorrentFile(data)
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
	// A download a safety check stopped: keep the file anyway, or download it again.
	mux.HandleFunc("POST /api/keep", byID(func(req idRequest) error { return m.Unblock(req.ID, true) }))
	mux.HandleFunc("POST /api/redownload", byID(func(req idRequest) error { return m.Unblock(req.ID, false) }))
	// Opens VirusTotal's page for a finished file. Only its SHA-256 goes there, never the file.
	mux.HandleFunc("POST /api/virustotal", func(w http.ResponseWriter, r *http.Request) {
		var req idRequest
		if !decode(w, r, &req) {
			return
		}
		sum, err := m.FileHash(r.Context(), req.ID)
		if err == nil {
			err = openFile("https://www.virustotal.com/gui/file/" + sum)
		}
		if err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		reply(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/open-file", byID(func(req idRequest) error {
		p, err := m.FinishedPath(req.ID)
		if err != nil {
			return err
		}
		return openFile(p)
	}))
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

// Recover turns a crash while handling one request into an error message, so a bug there
// can't close the app and its running downloads.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if e := recover(); e != nil {
				log.Printf("%s %s crashed: %v\n%s", r.Method, r.URL.Path, e, debug.Stack())
				fail(w, http.StatusInternalServerError, errors.New("something went wrong inside the app (details are in app.log)"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// Guard protects the loopback port from web pages. Any site you visit can make your
// browser send requests to 127.0.0.1, so we only accept requests that:
//   - are addressed to our exact host:port (blocks DNS-rebinding tricks),
//   - don't come from a web page origin (only browser extensions or local tools),
//   - carry the X-CSL header, which a web page can't add without a CORS preflight
//     that we never approve,
//   - are one of the two things the extension needs: ping and add. Everything else
//     (settings, open file, delete, history, shutdown) only works inside the app's own
//     window, so another extension or program can't use the port to, say, move the
//     download folder into Windows' Startup folder or read your download history.
func Guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		route := r.Method + " " + r.URL.Path
		switch {
		case route != "GET /api/ping" && route != "POST /api/add":
			fail(w, http.StatusForbidden, errors.New("only available inside the app window"))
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
