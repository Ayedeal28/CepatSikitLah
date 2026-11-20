// Package video downloads from video sites (YouTube and others) by driving yt-dlp, the
// open-source tool most video downloaders use. yt-dlp is installed separately so it can be
// updated as often as the sites change. What users download is their own responsibility.
package video

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// sites are hosts whose page links mean "the video on this page", not a file.
var sites = []string{
	"youtube.com", "youtu.be", "youtube-nocookie.com", "vimeo.com", "dailymotion.com", "dai.ly",
	"twitch.tv", "tiktok.com", "facebook.com", "fb.watch", "instagram.com", "x.com", "twitter.com",
	"reddit.com", "v.redd.it", "soundcloud.com", "bilibili.com", "streamable.com",
}

// IsVideoPage reports whether link is a page on a known video site.
func IsVideoPage(link string) bool {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
	host = strings.TrimPrefix(host, "m.")
	for _, s := range sites {
		if host == s || strings.HasSuffix(host, "."+s) {
			return (u.Path != "" && u.Path != "/") || u.RawQuery != "" // the site's home page isn't a video
		}
	}
	return false
}

// ErrNoYtDlp means yt-dlp isn't installed (or not where we look).
var ErrNoYtDlp = errors.New("video downloads need yt-dlp: open Settings, Video downloads, and press Install")

// Find returns yt-dlp's path: the configured one, else the first it finds (see findTool).
func Find(configured string) (string, error) {
	if configured != "" {
		if fi, err := os.Stat(configured); err == nil && !fi.IsDir() {
			return configured, nil
		}
	}
	if p := findTool("yt-dlp"); p != "" {
		return p, nil
	}
	return "", ErrNoYtDlp
}

// findTool looks for a program the way a fresh Windows session would: the app's own PATH,
// then the PATH as saved now (tools installed after the app started), then winget's
// link folder and package folders. "" when it isn't installed.
func findTool(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	exe := name + ".exe"
	candidates := []string{}
	for _, d := range freshPathDirs() {
		candidates = append(candidates, filepath.Join(d, exe))
	}
	if la := os.Getenv("LOCALAPPDATA"); la != "" {
		candidates = append(candidates, filepath.Join(la, "Microsoft", "WinGet", "Links", exe))
	}
	for _, g := range wingetPackageGlobs(exe) {
		matches, _ := filepath.Glob(g)
		candidates = append(candidates, matches...)
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	return ""
}

// HasFFmpeg: with ffmpeg, yt-dlp can merge the best video and audio streams (1080p and up);
// without it, it takes the best single file that has both (often 720p).
func HasFFmpeg(ytdlp string) bool { return ffmpegPath(ytdlp) != "" }

func ffmpegPath(ytdlp string) string {
	if p := filepath.Join(filepath.Dir(ytdlp), "ffmpeg.exe"); fileExists(p) {
		return p
	}
	return findTool("ffmpeg")
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// toolEnv is the app's environment with the PATH Windows has saved now, so yt-dlp finds
// ffmpeg and Deno (which YouTube downloads need) even if they were installed after the app started.
func toolEnv() []string {
	dirs := freshPathDirs()
	if len(dirs) == 0 {
		return nil // nil = inherit as is
	}
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "PATH=") {
			env = append(env, kv)
		}
	}
	return append(env, "PATH="+strings.Join(append(dirs, filepath.SplitList(os.Getenv("PATH"))...), string(os.PathListSeparator)))
}

// Options for one video download.
type Options struct {
	YtDlp      string
	URL        string
	Dir        string
	Cookie     string // the site's cookies, for videos that need a login
	LimitBytes int64  // bytes/second, 0 = unlimited
	OnTitle    func(title string)
	OnProgress func(done, size, speed int64)
}

// Markers our --print / --progress-template lines start with, so they can't be confused
// with yt-dlp's own messages.
const (
	markProgress = "CSLPROG "
	markTitle    = "CSLTITLE "
	markFile     = "CSLFILE "
)

// Download fetches one video into opt.Dir and returns the saved file. Cancelling ctx stops
// it; running it again with the same options continues from yt-dlp's .part file.
func Download(ctx context.Context, opt Options) (string, error) {
	format := "b" // best single file
	ffmpeg := ffmpegPath(opt.YtDlp)
	if ffmpeg != "" {
		format = "bv*+ba/b"
	}
	args := []string{
		"--newline", "--no-colors", "--no-playlist", "--progress",
		"--windows-filenames", "--no-mtime", "--continue",
		"-f", format, "--merge-output-format", "mp4",
		// Same resolution? Prefer H.264 + AAC: they play everywhere (AV1/VP9 need extra codecs on
		// some PCs). A higher resolution still wins, so 4K stays 4K.
		"-S", "res,vcodec:h264,acodec:m4a",
		"-P", opt.Dir, "-o", "%(title).150B [%(id)s].%(ext)s",
		"--progress-template", "download:" + markProgress + "%(progress.downloaded_bytes)s %(progress.total_bytes,progress.total_bytes_estimate)s %(progress.speed)s",
		"--print", "before_dl:" + markTitle + "%(title)s",
		"--print", "after_move:" + markFile + "%(filepath)s",
	}
	if ffmpeg != "" {
		args = append(args, "--ffmpeg-location", ffmpeg)
	}
	if opt.LimitBytes > 0 {
		args = append(args, "--limit-rate", strconv.FormatInt(opt.LimitBytes, 10))
	}
	if opt.Cookie != "" && !strings.ContainsAny(opt.Cookie, "\r\n") {
		args = append(args, "--add-header", "Cookie:"+opt.Cookie)
	}
	args = append(args, "--", opt.URL) // "--": a link can never be read as an option

	cmd := exec.CommandContext(ctx, opt.YtDlp, args...)
	cmd.Env = toolEnv()
	hideWindow(cmd)
	cmd.Cancel = func() error { return killTree(cmd) } // yt-dlp may have started ffmpeg too
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("couldn't start yt-dlp: %w", err)
	}
	lastErr := make(chan string, 1)
	go func() { lastErr <- lastErrorLine(stderr) }()

	var file string
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, markProgress):
			if opt.OnProgress != nil {
				opt.OnProgress(parseProgress(strings.TrimPrefix(line, markProgress)))
			}
		case strings.HasPrefix(line, markTitle):
			if opt.OnTitle != nil {
				opt.OnTitle(strings.TrimPrefix(line, markTitle))
			}
		case strings.HasPrefix(line, markFile):
			file = strings.TrimSpace(strings.TrimPrefix(line, markFile))
		}
	}
	waitErr := cmd.Wait()
	msg := <-lastErr
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if waitErr != nil {
		if msg == "" {
			msg = waitErr.Error()
		}
		log.Printf("yt-dlp failed for %s: %s", opt.URL, msg) // the raw reason, whatever friendly() makes of it
		if temporary(msg) {
			return "", &TemporaryError{friendly(msg)}
		}
		return "", errors.New(friendly(msg))
	}
	if file == "" {
		return "", errors.New("yt-dlp finished but didn't say where it saved the video")
	}
	return file, nil
}

// parseProgress reads "done total speed"; yt-dlp writes "NA" for unknown numbers.
func parseProgress(s string) (done, size, speed int64) {
	f := strings.Fields(s)
	num := func(i int) int64 {
		if i >= len(f) {
			return -1
		}
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return -1
		}
		return int64(v)
	}
	done, size, speed = num(0), num(1), num(2)
	if done < 0 {
		done = 0
	}
	if speed < 0 {
		speed = 0
	}
	return
}

// lastErrorLine keeps yt-dlp's last "ERROR:" line (its own explanation of what went wrong).
func lastErrorLine(r io.Reader) string {
	var last string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); strings.HasPrefix(l, "ERROR:") {
			last = strings.TrimSpace(strings.TrimPrefix(l, "ERROR:"))
		}
	}
	return last
}

// TemporaryError is a failure that usually goes away by itself: YouTube refusing a request
// for a moment (403), timeouts, dropped connections. The app retries these automatically.
type TemporaryError struct{ Msg string }

func (e *TemporaryError) Error() string { return e.Msg }

func temporary(msg string) bool {
	l := strings.ToLower(msg)
	for _, s := range []string{"http error 403", "http error 429", "http error 5", "timed out", "timeout",
		"connection reset", "connection aborted", "remote end closed", "incompleteread", "unable to download video data", "got error"} {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

// friendly rewords yt-dlp's most common errors.
func friendly(msg string) string {
	l := strings.ToLower(msg)
	switch {
	case temporary(msg):
		return "The video site refused or dropped the download for a moment. If this keeps happening, update yt-dlp in Settings (Video downloads)."
	case strings.Contains(l, "sign in to confirm") || strings.Contains(l, "login required") || strings.Contains(l, "private video"):
		return "This video needs you to be signed in. Use the browser extension's right-click \"Download with CepatSikitLah\" on the video page, so your login comes along."
	case strings.Contains(l, "video unavailable") || strings.Contains(l, "removed"):
		return "This video isn't available (removed, private or blocked in your country)."
	case strings.Contains(l, "unsupported url"):
		return "This page has no video yt-dlp knows how to download."
	case strings.Contains(l, "signature") || strings.Contains(l, "nsig") || strings.Contains(l, "please report this issue"):
		return "The site changed something and yt-dlp needs an update: Settings, Video downloads, Update. Then press resume."
	}
	return "yt-dlp: " + msg
}

// Probe asks yt-dlp for the video's title without downloading (used by the download dialog).
func Probe(ctx context.Context, ytdlp, link string) (string, error) {
	cmd := exec.CommandContext(ctx, ytdlp, "--no-playlist", "--skip-download", "--print", "%(title)s", "--", link)
	cmd.Env = toolEnv()
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
