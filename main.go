// CepatSikitLah desktop app. Build with:
//
//	go build -tags desktop,production -ldflags "-H windowsgui -s -w" -o CepatSikitLah.exe .
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Ayedeal28/CepatSikitLah/internal/api"
	"github.com/Ayedeal28/CepatSikitLah/internal/manager"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed frontend
var frontend embed.FS

func main() {
	cfg, err := os.UserConfigDir()
	if err != nil {
		fatal(err)
	}
	dataDir := filepath.Join(cfg, "CepatSikitLah")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		fatal(err)
	}
	// A windowed app has no console, so errors go to a log file next to the data.
	if f, err := os.OpenFile(filepath.Join(dataDir, "app.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		log.SetOutput(f)
		defer f.Close()
	}

	m, err := manager.New(dataDir)
	if err != nil {
		fatal(err)
	}

	var appCtx context.Context
	var listenMu sync.Mutex
	listenErr := ""
	mux := api.New(m, func() string {
		listenMu.Lock()
		defer listenMu.Unlock()
		return listenErr
	})
	// Folder picker only exists in the window, not for the extension.
	mux.HandleFunc("POST /api/pick-folder", func(w http.ResponseWriter, r *http.Request) {
		dir, err := wruntime.OpenDirectoryDialog(appCtx, wruntime.OpenDialogOptions{
			Title: "Choose download folder", DefaultDirectory: m.Settings().Dir,
		})
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"dir": dir})
	})

	// The extension talks to this loopback port; the window uses the same routes in-process.
	srv := &http.Server{Handler: api.Guard(mux), ReadHeaderTimeout: 10 * time.Second}
	if ln, err := net.Listen("tcp", api.Addr); err != nil {
		listenErr = "Browser extension can't connect: port 52880 is in use by another program."
		log.Printf("listen %s: %v", api.Addr, err)
	} else {
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("api server: %v", err)
				listenMu.Lock()
				listenErr = "Browser extension connection stopped: " + err.Error()
				listenMu.Unlock()
			}
		}()
	}

	assets, _ := fs.Sub(frontend, "frontend")
	err = wails.Run(&options.App{
		Title:            "CepatSikitLah",
		Width:            860,
		Height:           560,
		MinWidth:         520,
		MinHeight:        360,
		BackgroundColour: &options.RGBA{R: 250, G: 250, B: 249, A: 255},
		AssetServer:      &assetserver.Options{Assets: assets, Handler: mux},
		OnStartup:        func(ctx context.Context) { appCtx = ctx },
		OnShutdown: func(ctx context.Context) {
			shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			srv.Shutdown(shutdown)
			m.Close() // stops downloads and saves progress; they resume next start
		},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: "cepatsikitlah-7c1f0e2a",
			OnSecondInstanceLaunch: func(options.SecondInstanceData) {
				wruntime.WindowUnminimise(appCtx)
				wruntime.Show(appCtx)
			},
		},
	})
	if err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	log.Print(err)
	os.Exit(1)
}
