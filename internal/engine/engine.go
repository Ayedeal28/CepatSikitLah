// Package engine downloads one HTTP(S) file over many connections, with resume.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

// UserAgent is sent with every request. Go's default ("Go-http-client") is blocked by many servers.
var UserAgent = "CepatSikitLah/0.2"

const (
	maxAttempts = 5
	minSplit    = 1 << 20 // don't split a range when less than 2x this is left
	bufSize     = 128 << 10
	// LimiterBurst is the smallest burst a speed Limiter may have (one read).
	LimiterBurst = bufSize
)

// waitAll waits until every limiter (nil ones are skipped) allows n more bytes.
func waitAll(ctx context.Context, n int, lims ...*rate.Limiter) error {
	for _, lim := range lims {
		if lim == nil || n == 0 {
			continue
		}
		if err := lim.WaitN(ctx, n); err != nil {
			return err
		}
	}
	return nil
}

// idleTimeout drops a connection that sends no data for this long, so it can be retried.
var idleTimeout = 20 * time.Second

var ErrStalled = errors.New("connection stalled")

// StatusError is an HTTP error answer from the server, such as 404 or 503.
type StatusError struct {
	Code   int
	Status string
}

func (e *StatusError) Error() string { return "server returned " + e.Status }

// NewClient returns a client tuned for many parallel connections to one server.
// proxy is the proxy setting (see ProxyFunc); "" uses the system proxy.
func NewClient(proxy string) (*http.Client, error) {
	proxyFn, err := ProxyFunc(proxy)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 proxyFn,
			ResponseHeaderTimeout: 30 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			MaxIdleConnsPerHost:   64, // default is 2: retries and splits would reconnect every time
			// HTTP/2 is deliberately off (custom Transport without ForceAttemptHTTP2):
			// it would squeeze all "parallel" connections into one TCP stream.
		},
		CheckRedirect: checkRedirect,
	}, nil
}

// Retarget points saved progress at a new link for the same file (an expired link that
// was refreshed), so the download continues instead of starting over. The caller must
// have checked that the new link serves a file of the same size.
func Retarget(path, newURL, validator string) error {
	st := loadState(path + ".state.json")
	if st == nil {
		return nil // nothing saved yet: the download simply starts with the new link
	}
	st.URL, st.Validator = newURL, validator
	return (&job{st: st}).save(path + ".state.json")
}

var ErrInsecureRedirect = errors.New("the server tried to switch this secure (https) link to an insecure (http) one, so it was stopped for your safety")

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many redirects")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return fmt.Errorf("redirect to unsupported link type %q", req.URL.Scheme)
	}
	// A file fetched over plain http can be swapped on the way; don't let https quietly become http.
	if via[0].URL.Scheme == "https" && req.URL.Scheme == "http" {
		return ErrInsecureRedirect
	}
	return nil
}

// Info is what the server tells us before downloading.
type Info struct {
	Size      int64  // -1 if unknown
	Ranges    bool   // server can send parts of the file
	Name      string // safe file name suggested by the server or URL
	Validator string // ETag or Last-Modified, to detect the file changing between runs
	WebPage   bool   // the server sent an HTML page, not a file (often a login page)
}

var ErrWebPage = errors.New("this link opens a web page, not a file. If the site needs you to log in, start the download from your browser")

// ErrNoSpace is returned (wrapped, with sizes) when the disk can't hold the file.
var ErrNoSpace = errors.New("not enough disk space")

// Options for one download.
type Options struct {
	URL         string
	Path        string // final file; <Path>.part and <Path>.state.json are used while running
	Connections int
	Header      http.Header // extra headers such as Cookie and Referer, may be nil
	// Limiter caps speed in bytes/second, shared across downloads. Nil means unlimited.
	// Its burst must be at least LimiterBurst.
	Limiter *rate.Limiter
	// ItemLimiter caps just this download (on top of Limiter). Nil means no extra cap.
	ItemLimiter *rate.Limiter
	// OnProgress is called about twice a second, and once at the end.
	OnProgress func(done, size, speed int64)
}

// chunk is a byte range [Start, End] (inclusive). End and Done change while downloading
// (End shrinks when another connection takes over half), so they are accessed atomically.
type chunk struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Done  int64 `json:"done"`
	busy  bool  // a connection is working on it; guarded by job.mu
}

func (c *chunk) left() int64 {
	return atomic.LoadInt64(&c.End) - (c.Start + atomic.LoadInt64(&c.Done)) + 1
}

type state struct {
	URL       string   `json:"url"`
	Size      int64    `json:"size"`
	Validator string   `json:"validator"`
	Chunks    []*chunk `json:"chunks"`
}

func newGet(ctx context.Context, rawURL string, extra http.Header) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range extra {
		req.Header[k] = v
	}
	req.Header.Set("User-Agent", UserAgent)
	return req, nil
}

// Probe asks for the first byte to learn the size, name and whether ranges work.
func Probe(ctx context.Context, client *http.Client, rawURL string, header http.Header) (Info, error) {
	req, err := newGet(ctx, rawURL, header)
	if err != nil {
		return Info{}, err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := client.Do(req)
	if err != nil {
		return Info{}, err
	}
	resp.Body.Close()

	info := Info{Size: -1, Name: nameFrom(resp)}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	disp, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	info.WebPage = (ct == "text/html" || ct == "application/xhtml+xml") && disp != "attachment"
	if v := resp.Header.Get("ETag"); v != "" && !strings.HasPrefix(v, "W/") {
		info.Validator = v
	} else {
		info.Validator = resp.Header.Get("Last-Modified")
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		cr := resp.Header.Get("Content-Range") // "bytes 0-0/12345"
		if i := strings.LastIndex(cr, "/"); i >= 0 {
			if n, err := strconv.ParseInt(cr[i+1:], 10, 64); err == nil && n > 0 {
				info.Size, info.Ranges = n, true
			}
		}
	case http.StatusOK:
		info.Size = resp.ContentLength
	default:
		return info, &StatusError{Code: resp.StatusCode, Status: resp.Status}
	}
	return info, nil
}

func nameFrom(resp *http.Response) string {
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		if n := params["filename"]; n != "" {
			return SafeName(n)
		}
	}
	if p, err := url.PathUnescape(path.Base(resp.Request.URL.Path)); err == nil {
		return SafeName(p)
	}
	return SafeName(path.Base(resp.Request.URL.Path))
}

// SafeName turns a server-supplied name into a plain file name that can't escape the
// download folder or hit reserved Windows names.
func SafeName(name string) string {
	name = strings.Map(func(r rune) rune {
		// The last two ranges flip text direction, to make "exe.pdf" out of "fdp.exe".
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) || r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if len(name) > 200 {
		ext := path.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		name = strings.ToValidUTF8(name[:200-len(ext)], "") + ext
	}
	base := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	switch base {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		name = "_" + name
	}
	if name == "" {
		return "download"
	}
	return name
}

type job struct {
	opt    Options
	client *http.Client
	f      *os.File
	mu     sync.Mutex // guards st.Chunks (the slice) and chunk.busy
	st     *state
}

// Download fetches opt.URL into opt.Path. If interrupted (ctx cancelled or an error),
// calling it again with the same URL and Path resumes. It returns the path the file was
// saved as: opt.Path, or "name (1).ext" if a file appeared at opt.Path meanwhile.
func Download(ctx context.Context, client *http.Client, opt Options) (string, error) {
	if opt.Connections < 1 {
		opt.Connections = 1
	}
	if opt.OnProgress == nil {
		opt.OnProgress = func(int64, int64, int64) {}
	}
	info, err := Probe(ctx, client, opt.URL, opt.Header)
	if err != nil {
		return "", err
	}
	if info.WebPage {
		return "", ErrWebPage
	}
	if !info.Ranges {
		if err := checkSpace(opt.Path, info.Size); err != nil {
			return "", err
		}
		return downloadSingle(ctx, client, opt)
	}

	statePath, partPath := opt.Path+".state.json", opt.Path+".part"
	st := loadState(statePath)
	// Saved progress is only true if the .part file it describes is still there, whole.
	// Without this, a deleted .part would resume as a file full of zeros.
	if fi, err := os.Stat(partPath); err != nil || fi.Size() != info.Size {
		st = nil
	}
	if st == nil || st.URL != opt.URL || st.Size != info.Size || st.Validator != info.Validator {
		st = newState(opt.URL, info.Size, info.Validator, opt.Connections)
	}
	if err := checkSpace(opt.Path, (&job{st: st}).remaining()); err != nil {
		return "", err
	}

	f, err := os.OpenFile(partPath, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return "", err
	}
	if err := f.Truncate(info.Size); err != nil {
		f.Close()
		return "", err
	}

	j := &job{opt: opt, client: client, f: f, st: st}
	ctx, cancel := context.WithCancel(ctx)
	stopReport := make(chan struct{})
	reportDone := make(chan struct{})
	go func() {
		defer close(reportDone)
		j.report(statePath, stopReport)
	}()

	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	for range opt.Connections {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := j.worker(ctx); err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
				cancel() // one range failed for good: stop the rest and keep progress for resume
			}
		}()
	}
	wg.Wait()
	cancel()
	close(stopReport)
	<-reportDone

	if firstErr == nil && j.remaining() > 0 {
		firstErr = errors.New("download ended with missing data")
	}
	if firstErr != nil {
		serr := j.flushAndSave(statePath)
		f.Close()
		if serr != nil {
			return "", errors.Join(firstErr, serr)
		}
		return "", firstErr
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	final, err := finish(partPath, opt.Path)
	if err != nil {
		return "", err
	}
	os.Remove(statePath)
	return final, nil
}

// spaceMargin is kept free so a full download can't leave Windows with zero bytes.
const spaceMargin = 50 << 20

// checkSpace fails early when the disk can't hold need more bytes.
func checkSpace(target string, need int64) error {
	if need <= 0 {
		return nil
	}
	free, err := FreeSpace(filepath.Dir(target))
	if err != nil {
		return nil // can't tell (network drive etc.): let the writes find out
	}
	if free < need+spaceMargin {
		return fmt.Errorf("%w: this file needs %s more but only %s is free", ErrNoSpace, Human(need), Human(free))
	}
	return nil
}

// finish moves the finished .part file to want, or to "name (n).ext" if something
// already exists at want, so a finished download never overwrites a file.
// shortcut: check-then-rename has a tiny race window; use a no-replace rename if it ever matters.
func finish(part, want string) (string, error) {
	ext := filepath.Ext(want)
	stem := strings.TrimSuffix(want, ext)
	for i := 0; i < 1000; i++ {
		p := want
		if i > 0 {
			p = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		if _, err := os.Lstat(p); err == nil {
			continue
		}
		return p, os.Rename(part, p)
	}
	return "", fmt.Errorf("couldn't find a free name for %s", want)
}

// Human formats a byte count like "1.5 GiB".
func Human(b int64) string {
	if b < 0 {
		return "?"
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func newState(rawURL string, size int64, validator string, n int) *state {
	if int64(n) > size {
		n = int(size)
	}
	part := size / int64(n)
	st := &state{URL: rawURL, Size: size, Validator: validator}
	for i := range n {
		start := int64(i) * part
		end := start + part - 1
		if i == n-1 {
			end = size - 1
		}
		st.Chunks = append(st.Chunks, &chunk{Start: start, End: end})
	}
	return st
}

// next gives a connection something to do: an idle unfinished range, or, when there is
// none, the second half of the range with the most left (so no connection sits idle
// while one slow one finishes the end of the file).
func (j *job) next() *chunk {
	j.mu.Lock()
	defer j.mu.Unlock()
	var best *chunk
	var bestLeft int64
	for _, c := range j.st.Chunks {
		left := c.left()
		if left <= 0 {
			continue
		}
		if !c.busy {
			c.busy = true
			return c
		}
		if left > bestLeft {
			best, bestLeft = c, left
		}
	}
	if best == nil || bestLeft < 2*minSplit {
		return nil
	}
	mid := best.Start + atomic.LoadInt64(&best.Done) + bestLeft/2
	nc := &chunk{Start: mid, End: atomic.LoadInt64(&best.End), busy: true}
	// The old owner may write a few bytes past its new End before it notices. They are the
	// same bytes the new owner writes there, so that overlap is harmless.
	atomic.StoreInt64(&best.End, mid-1)
	j.st.Chunks = append(j.st.Chunks, nc)
	return nc
}

func (j *job) worker(ctx context.Context) error {
	for {
		c := j.next()
		if c == nil {
			return nil
		}
		err := j.fetchChunk(ctx, c)
		j.mu.Lock()
		c.busy = false
		j.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

func (j *job) fetchChunk(ctx context.Context, c *chunk) error {
	var err error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		before := atomic.LoadInt64(&c.Done)
		if err = j.fetchOnce(ctx, c); err == nil || ctx.Err() != nil {
			return err
		}
		if atomic.LoadInt64(&c.Done) > before {
			attempt = 0 // it made progress, so only give up after maxAttempts failures in a row
		}
	}
	return fmt.Errorf("bytes %d-%d failed after %d attempts: %w", c.Start, atomic.LoadInt64(&c.End), maxAttempts, err)
}

func (j *job) fetchOnce(parent context.Context, c *chunk) (err error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	idle := time.AfterFunc(idleTimeout, func() { cancel(ErrStalled) })
	defer idle.Stop()
	defer func() {
		if err != nil && context.Cause(ctx) == ErrStalled {
			err = ErrStalled
		}
	}()

	pos := c.Start + atomic.LoadInt64(&c.Done)
	end := atomic.LoadInt64(&c.End)
	if pos > end {
		return nil
	}
	req, err := newGet(ctx, j.opt.URL, j.opt.Header)
	if err != nil {
		return err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", pos, end))
	if j.st.Validator != "" {
		req.Header.Set("If-Range", j.st.Validator) // file changed on the server -> 200, rejected below
	}
	resp, err := j.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// A server that ignores our range would write the wrong bytes at this offset.
	if resp.StatusCode != http.StatusPartialContent ||
		!strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", pos)) {
		if resp.StatusCode == http.StatusOK && j.st.Validator != "" {
			return errors.New("the file changed on the server; remove it and download again")
		}
		return fmt.Errorf("bytes %d-%d: unexpected response %s", pos, end, resp.Status)
	}

	buf := make([]byte, bufSize)
	for {
		nr, rerr := resp.Body.Read(buf)
		if nr > 0 {
			idle.Reset(idleTimeout)
			if left := atomic.LoadInt64(&c.End) - pos + 1; int64(nr) > left {
				nr = int(max(left, 0))
			}
			if _, err := j.f.WriteAt(buf[:nr], pos); err != nil {
				return err
			}
			if err := waitAll(ctx, nr, j.opt.Limiter, j.opt.ItemLimiter); err != nil {
				return err
			}
			pos += int64(nr)
			// Count bytes only after they are written, so saved state never overclaims.
			atomic.AddInt64(&c.Done, int64(nr))
		}
		if pos > atomic.LoadInt64(&c.End) {
			return nil // finished, or another connection took over the rest
		}
		if rerr == io.EOF {
			return io.ErrUnexpectedEOF
		}
		if rerr != nil {
			return rerr
		}
	}
}

func (j *job) remaining() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	var r int64
	for _, c := range j.st.Chunks {
		r += max(c.left(), 0)
	}
	return r
}

// report calls OnProgress and saves state until stop closes.
func (j *job) report(statePath string, stop <-chan struct{}) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	size := j.st.Size
	last, lastT := size-j.remaining(), time.Now()
	var speed float64
	saves := 0
	for {
		select {
		case <-stop:
			j.opt.OnProgress(size-j.remaining(), size, 0)
			return
		case now := <-t.C:
			done := size - j.remaining()
			inst := float64(done-last) / now.Sub(lastT).Seconds()
			speed = 0.7*speed + 0.3*inst // smoothed so the number doesn't jump around
			last, lastT = done, now
			j.opt.OnProgress(done, size, int64(speed))
			if saves++; saves%2 == 0 {
				j.flushAndSave(statePath) // best effort; the final save reports errors
			}
		}
	}
}

func loadState(p string) *state {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var st state
	if json.Unmarshal(data, &st) != nil || len(st.Chunks) == 0 {
		return nil
	}
	return &st
}

// flushAndSave makes the downloaded bytes durable before the progress record that counts
// them, so after a power cut the record never claims data the disk lost.
func (j *job) flushAndSave(p string) error {
	if j.f != nil {
		if err := j.f.Sync(); err != nil {
			return err
		}
	}
	return j.save(p)
}

func (j *job) save(p string) error {
	j.mu.Lock()
	snap := state{URL: j.st.URL, Size: j.st.Size, Validator: j.st.Validator}
	for _, c := range j.st.Chunks {
		snap.Chunks = append(snap.Chunks, &chunk{Start: c.Start, End: atomic.LoadInt64(&c.End), Done: atomic.LoadInt64(&c.Done)})
	}
	j.mu.Unlock()
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	// Write then rename so a crash mid-save can't leave a corrupt state file.
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// downloadSingle is used when the server can't send parts: one connection, no resume.
func downloadSingle(parent context.Context, client *http.Client, opt Options) (final string, err error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	idle := time.AfterFunc(idleTimeout, func() { cancel(ErrStalled) })
	defer idle.Stop()
	defer func() {
		if err != nil && context.Cause(ctx) == ErrStalled {
			err = ErrStalled
		}
	}()

	req, err := newGet(ctx, opt.URL, opt.Header)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", &StatusError{Code: resp.StatusCode, Status: resp.Status}
	}
	part := opt.Path + ".part"
	f, err := os.Create(part)
	if err != nil {
		return "", err
	}
	size := resp.ContentLength
	var done int64
	lastReport, lastDone := time.Now(), int64(0)
	buf := make([]byte, bufSize)
	for {
		nr, rerr := resp.Body.Read(buf)
		if nr > 0 {
			idle.Reset(idleTimeout)
			if _, err := f.Write(buf[:nr]); err != nil {
				f.Close()
				return "", err
			}
			if err := waitAll(ctx, nr, opt.Limiter, opt.ItemLimiter); err != nil {
				f.Close()
				return "", err
			}
			done += int64(nr)
			if now := time.Now(); now.Sub(lastReport) >= 500*time.Millisecond {
				opt.OnProgress(done, size, int64(float64(done-lastDone)/now.Sub(lastReport).Seconds()))
				lastReport, lastDone = now, done
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return "", rerr
		}
	}
	if size > 0 && done != size {
		f.Close()
		return "", io.ErrUnexpectedEOF
	}
	opt.OnProgress(done, done, 0)
	if err := f.Close(); err != nil {
		return "", err
	}
	return finish(part, opt.Path)
}
