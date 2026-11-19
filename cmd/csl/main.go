// Command csl is the command-line version: download one link from a terminal.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path"

	"github.com/Ayedeal28/CepatSikitLah/internal/engine"
)

func main() {
	n := flag.Int("n", 8, "number of parallel connections")
	out := flag.String("o", "", "output file (default: name from the server or URL)")
	flag.StringVar(&engine.UserAgent, "ua", engine.UserAgent, "User-Agent header to send")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: csl [-n 8] [-o file] [-ua agent] URL")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	rawURL := flag.Arg(0)
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		fmt.Fprintln(os.Stderr, "need an http:// or https:// URL")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	client, err := engine.NewClient("")
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	if *out == "" {
		*out = engine.SafeName(path.Base(u.Path))
		if info, err := engine.Probe(ctx, client, rawURL, nil); err == nil {
			*out = info.Name
		}
	}

	saved, err := engine.Download(ctx, client, engine.Options{
		URL: rawURL, Path: *out, Connections: *n,
		OnProgress: func(done, size, speed int64) {
			pct := 0.0
			if size > 0 {
				pct = float64(done) * 100 / float64(size)
			}
			// Fixed width so a shorter line fully overwrites the previous one.
			fmt.Printf("\r%5.1f%%  %10s / %-10s  %10s/s", pct, engine.Human(done), engine.Human(size), engine.Human(speed))
		},
	})
	fmt.Println()
	if err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Println("paused. Run the same command again to resume.")
			os.Exit(130)
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	fmt.Println("saved", saved)
}
