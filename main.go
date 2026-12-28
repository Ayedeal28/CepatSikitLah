// CepatSikitLah desktop app. Build with `make` (see Makefile).
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/systray"
	"github.com/Ayedeal28/CepatSikitLah/internal/api"
	"github.com/Ayedeal28/CepatSikitLah/internal/engine"
	"github.com/Ayedeal28/CepatSikitLah/internal/manager"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// version is set by release builds: -ldflags "-X main.version=v1.2.3".
var version = "dev"

const releasesURL = "https://github.com/Ayedeal28/CepatSikitLah/releases/"

//go:embed frontend
var frontend embed.FS

//go:embed build/icon.ico
var trayIcon []byte

// app holds the state the window shows besides the download list.
type app struct {
	ctx context.Context
	m   *manager.Manager

	mu        sync.Mutex
	listenErr string
	clip      string // a copied link the window offers to download
	clipLast  string // last clipboard text seen, so one copy prompts once
	update    map[string]string
}

func main() {
	cfg, err := os.UserConfigDir()
	if err != nil {
		fatal(err)
	}
	dataDir := filepath.Join(cfg, "CepatSikitLah")
	// Run from Windows' "Installed apps": uninstall, then exit without opening the app.
	if slices.Contains(os.Args[1:], "--uninstall") {
		uninstall(dataDir)
		return
	}
	// Started by the installer: wait for the copy that installed us to quit (only one runs).
	if i := slices.Index(os.Args, "--wait-pid"); i > 0 && i+1 < len(os.Args) {
		if pid, err := strconv.Atoi(os.Args[i+1]); err == nil {
			waitForPID(pid)
		}
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		fatal(err)
	}
	// A windowed app has no console, so errors go to a log file next to the data.
	if f, err := os.OpenFile(filepath.Join(dataDir, "app.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		log.SetOutput(f)
		defer f.Close()
	}
	engine.UserAgent = "CepatSikitLah/" + strings.TrimPrefix(version, "v")

	m, err := manager.New(dataDir)
	if err != nil {
		fatal(err)
	}
	a := &app{m: m}
	m.OnFinished = a.notify
	m.OnPower = power
	m.OnPending = func(manager.Item) { a.show() } // the download dialog needs the window
	refreshAutostart()
	mux := api.New(m, a.status)
	a.windowRoutes(mux)

	// The extension talks to this loopback port; the window uses the same routes in-process.
	srv := &http.Server{Handler: api.Guard(api.Recover(mux)), ReadHeaderTimeout: 10 * time.Second}
	if ln, err := net.Listen("tcp", api.Addr); err != nil {
		a.listenErr = "Browser extension can't connect: port 52880 is in use by another program."
		log.Printf("listen %s: %v", api.Addr, err)
	} else {
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("api server: %v", err)
				a.mu.Lock()
				a.listenErr = "Browser extension connection stopped: " + err.Error()
				a.mu.Unlock()
			}
		}()
	}

	assets, _ := fs.Sub(frontend, "frontend")
	err = wails.Run(&options.App{
		Title:             "CepatSikitLah Downloader",
		Width:             1120,
		Height:            740,
		MinWidth:          640,
		MinHeight:         480,
		BackgroundColour:  &options.RGBA{R: 230, G: 233, B: 239, A: 255}, // the theme's base color
		AssetServer:       &assetserver.Options{Assets: assets, Handler: api.Recover(mux)},
		HideWindowOnClose: true,                                     // closing hides to the tray; downloads keep going
		StartHidden:       slices.Contains(os.Args[1:], "--hidden"), // started with Windows
		OnStartup: func(ctx context.Context) {
			a.mu.Lock()
			a.ctx = ctx
			a.mu.Unlock()
			if err := wruntime.InitializeNotifications(ctx); err != nil {
				log.Printf("notifications unavailable: %v", err)
			}
			wruntime.OnNotificationResponse(ctx, func(wruntime.NotificationResult) { a.show() })
			guardFocus()
			go a.tray()
			go a.watchClipboard()
			go a.checkUpdate()
		},
		OnShutdown: func(ctx context.Context) {
			systray.Quit()
			shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			srv.Shutdown(shutdown)
			m.Close() // stops downloads and saves progress; they resume next start
		},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               "cepatsikitlah-7c1f0e2a",
			OnSecondInstanceLaunch: func(options.SecondInstanceData) { a.show() },
		},
	})
	if err != nil {
		fatal(err)
	}
}

// notify shows a Windows notification when a download finishes or fails for good.
// Clicking it opens the window.
func (a *app) notify(it manager.Item) {
	a.mu.Lock()
	ctx := a.ctx
	a.mu.Unlock()
	if ctx == nil {
		return // finished before the window was ready (a resumed download): no notification
	}
	opt := wruntime.NotificationOptions{ID: it.ID, Title: "Download finished", Body: it.Name}
	if it.Status == manager.Failed {
		opt.Title, opt.Body = "Download failed", it.Name+": "+it.Error
	}
	if err := wruntime.SendNotification(ctx, opt); err != nil {
		log.Printf("notification: %v", err)
	}
}

func (a *app) show() {
	wruntime.WindowShow(a.ctx)
	wruntime.WindowUnminimise(a.ctx)
}

func (a *app) tray() {
	// The tray needs its own OS thread with its own message loop on Windows.
	runtime.LockOSThread()
	systray.Run(func() {
		systray.SetIcon(trayIcon)
		systray.SetTooltip("CepatSikitLah Downloader")
		systray.SetOnTapped(a.show)
		open := systray.AddMenuItem("Open CepatSikitLah", "Show the window")
		systray.AddSeparator()
		quit := systray.AddMenuItem("Quit", "Stop downloads and exit")
		go func() {
			for {
				select {
				case <-open.ClickedCh:
					a.show()
				case <-quit.ClickedCh:
					wruntime.Quit(a.ctx)
					return
				}
			}
		}()
	}, nil)
}

func (a *app) status() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string]any{"version": version, "listenError": a.listenErr, "clipboard": a.clip, "autostart": autostart(), "installed": installed()}
	if a.update != nil {
		out["update"] = a.update
	}
	return out
}

// Routes that only make sense inside the window, not for the extension.
func (a *app) windowRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/pick-folder", func(w http.ResponseWriter, r *http.Request) {
		dir, err := wruntime.OpenDirectoryDialog(a.ctx, wruntime.OpenDialogOptions{
			Title: "Choose download folder", DefaultDirectory: a.m.Settings().Dir,
		})
		if err != nil {
			replyErr(w, err)
			return
		}
		reply(w, map[string]string{"dir": dir})
	})
	// Install: copy to Programs, Start menu shortcut, "Installed apps" entry, then reopen
	// from the installed copy.
	mux.HandleFunc("POST /api/install", func(w http.ResponseWriter, r *http.Request) {
		target, err := install()
		if err != nil {
			log.Printf("install: %v", err)
			replyErr(w, err)
			return
		}
		reply(w, map[string]string{"path": target})
		go func() {
			time.Sleep(500 * time.Millisecond) // let the reply reach the window
			if err := relaunch(target); err != nil {
				log.Printf("relaunch: %v", err)
				return
			}
			wruntime.Quit(a.ctx)
		}()
	})
	mux.HandleFunc("POST /api/autostart", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			On bool `json:"on"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
			replyErr(w, errors.New("bad request body"))
			return
		}
		if err := setAutostart(req.On); err != nil {
			replyErr(w, err)
			return
		}
		reply(w, map[string]bool{"on": autostart()})
	})
	mux.HandleFunc("POST /api/clipboard-dismiss", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.clip = ""
		a.mu.Unlock()
		reply(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/open-update", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		u := a.update["url"]
		a.mu.Unlock()
		// Only ever open our own releases page, whatever the API returned.
		if !strings.HasPrefix(u, releasesURL) {
			replyErr(w, errors.New("no update"))
			return
		}
		wruntime.BrowserOpenURL(a.ctx, u)
		reply(w, map[string]bool{"ok": true})
	})
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func replyErr(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

// watchClipboard offers copied download links in the window, like IDM does.
func (a *app) watchClipboard() {
	first := true
	for {
		text, err := wruntime.ClipboardGetText(a.ctx)
		text = strings.TrimSpace(text)
		a.mu.Lock()
		if err == nil && text != a.clipLast {
			a.clipLast = text
			// Whatever was copied before the app started isn't a fresh copy.
			if !first && downloadable(text) && !a.inList(text) {
				a.clip = text
			}
		}
		a.mu.Unlock()
		first = false
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func (a *app) inList(link string) bool {
	for _, it := range a.m.List() {
		if it.URL == link {
			return true
		}
	}
	return false
}

var fileExts = map[string]bool{
	".zip": true, ".rar": true, ".7z": true, ".tar": true, ".gz": true, ".xz": true, ".bz2": true,
	".exe": true, ".msi": true, ".iso": true, ".img": true, ".dmg": true, ".apk": true, ".deb": true, ".rpm": true,
	".mp4": true, ".mkv": true, ".avi": true, ".mov": true, ".webm": true, ".mp3": true, ".flac": true, ".wav": true,
	".pdf": true, ".epub": true, ".torrent": true, ".bin": true,
}

// downloadable is true for magnet links and links that point at a file, not at a web page.
func downloadable(s string) bool {
	if len(s) > 4096 || strings.ContainsAny(s, " \r\n\t") {
		return false
	}
	if strings.HasPrefix(s, "magnet:?") {
		return true
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return fileExts[strings.ToLower(path.Ext(u.Path))]
}

// checkUpdate asks GitHub once whether a newer release exists. It only shows a link;
// nothing is downloaded or run automatically.
func (a *app) checkUpdate() {
	if version == "dev" {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/Ayedeal28/CepatSikitLah/releases/latest", nil)
	req.Header.Set("User-Agent", engine.UserAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("update check: %v", err)
		return
	}
	defer resp.Body.Close()
	var rel struct {
		Tag string `json:"tag_name"`
		URL string `json:"html_url"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel) != nil {
		return
	}
	if newer(rel.Tag, version) && strings.HasPrefix(rel.URL, releasesURL) {
		a.mu.Lock()
		a.update = map[string]string{"version": rel.Tag, "url": rel.URL}
		a.mu.Unlock()
	}
}

// newer compares "v1.2.3" style versions.
func newer(a, b string) bool {
	var x, y [3]int
	fmt.Sscanf(strings.TrimPrefix(a, "v"), "%d.%d.%d", &x[0], &x[1], &x[2])
	fmt.Sscanf(strings.TrimPrefix(b, "v"), "%d.%d.%d", &y[0], &y[1], &y[2])
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func fatal(err error) {
	log.Print(err)
	os.Exit(1)
}
