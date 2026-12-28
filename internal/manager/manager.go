// Package manager keeps the download list: queueing, pause/resume, persistence, torrents.
package manager

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Ayedeal28/CepatSikitLah/internal/engine"
	"github.com/Ayedeal28/CepatSikitLah/internal/video"
	alog "github.com/anacrolix/log"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"
)

type Status string

const (
	Queued  Status = "queued"
	Running Status = "downloading"
	Paused  Status = "paused"
	Done    Status = "done"
	Failed  Status = "error"
	Seeding Status = "seeding" // finished torrent still sharing with others (see SeedRatio)
	Pending Status = "pending" // just added, waiting for the user to confirm in the download dialog
)

const (
	KindHTTP    = "http"
	KindTorrent = "torrent"
	KindVideo   = "video" // a page on a video site (YouTube...), downloaded with yt-dlp
)

// Item is one entry in the download list.
type Item struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	URL     string    `json:"url"`               // http(s) link or magnet link
	Torrent []byte    `json:"torrent,omitempty"` // .torrent file contents, when added from a file
	Name    string    `json:"name"`
	Path    string    `json:"path"` // http: the file; torrent: the file or folder
	Status  Status    `json:"status"`
	Error   string    `json:"error,omitempty"`
	Size    int64     `json:"size"` // -1 or 0 while unknown
	Done    int64     `json:"done"`
	Speed   int64     `json:"speed"`
	Added   time.Time `json:"added"`
	// Torrents only: the files inside, and indexes of the ones the user unticked.
	Files []TorrentFile `json:"files,omitempty"`
	Skip  []int         `json:"skip,omitempty"`
	Hash  string        `json:"hash,omitempty"` // torrent info hash, to spot the same torrent added twice
	// Auth is the browser's Cookie/Referer for this link, encrypted with Windows DPAPI, so a
	// download that needs a login can resume after a restart. Deleted when it finishes.
	Auth string `json:"auth,omitempty"`
	// Torrents: the folder its files live in (fixed once chosen) and bytes shared while seeding.
	Dir      string `json:"dir,omitempty"`
	Uploaded int64  `json:"uploaded,omitempty"`
	// Chosen in the download dialog: a speed cap for just this download, and the SHA-256 the
	// finished file must match (from the website), so corruption or tampering is caught.
	LimitKB int64  `json:"limitKB,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Note    string `json:"note,omitempty"` // what it's doing right now besides downloading ("Scanning...")

	// Safety (see safety.go).
	Programs []string `json:"programs,omitempty"` // torrents: programs inside, for the warning before starting
	Warnings []string `json:"warnings,omitempty"` // filled in by List for the download dialog
	Fetched  bool     `json:"fetched,omitempty"`  // fully downloaded; only the safety checks are left
	Blocked  bool     `json:"blocked,omitempty"`  // a safety check stopped it: the user decides (Unblock)
	Unsafe   string   `json:"unsafe,omitempty"`   // kept despite this warning
	Scanned  bool     `json:"scanned,omitempty"`  // an antivirus scan found nothing

	header   http.Header // Cookie/Referer from the browser; on disk only encrypted (Auth)
	cancel   context.CancelFunc
	done     chan struct{} // closed when the running download has fully stopped
	running  bool          // a run goroutine exists; a new one must not start until it ends
	filesVer int           // bumped when Skip changes, so a running torrent re-applies it
	retries  int           // automatic retries used since the last success or manual resume
	retryAt  time.Time     // don't restart before this (automatic retry backoff)
}

// maxRetries automatic retries happen after a network problem, waiting longer each time.
const maxRetries = 5

var retryDelay = func(n int) time.Duration { return 15 * time.Second << (n - 1) } // 15s, 30s, 1m, 2m, 4m

type TorrentFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// Settings the user can change.
type Settings struct {
	Dir          string `json:"dir"`
	Connections  int    `json:"connections"`  // per HTTP download
	MaxActive    int    `json:"maxActive"`    // downloads running at once
	SpeedLimitKB int64  `json:"speedLimitKB"` // total, in KiB/s; 0 = unlimited
	Schedule     bool   `json:"schedule"`     // only download between From and To
	From         string `json:"from"`         // "HH:MM", local time
	To           string `json:"to"`
	Days         []int  `json:"days"`       // schedule weekdays, 0 = Sunday; empty = every day
	Categories   bool   `json:"categories"` // sort into Video, Music, ... subfolders
	Proxy        string `json:"proxy"`      // "" = system proxy, "none", or a proxy URL
	// SeedRatio keeps a finished torrent sharing until it uploaded this many times its size.
	// 0 = stop sharing as soon as it's downloaded.
	SeedRatio float64 `json:"seedRatio"`
	// ResumeOnStart continues unfinished downloads when the app opens. Off: they wait
	// (paused) until you press Start. Downloads waiting for the schedule always keep waiting.
	ResumeOnStart bool `json:"resumeOnStart"`
	// The "skip" names make the safe choice the default for old settings files too:
	// a missing key means the download dialog shows and Defender scans.
	SkipAddDialog bool   `json:"skipAddDialog"` // add straight away, no download dialog
	SkipScan      bool   `json:"skipScan"`      // don't scan finished downloads with Defender
	YtDlp         string `json:"ytdlp"`         // yt-dlp.exe for video sites; "" = find it
}

func (s *Settings) validate() error {
	if s.Connections < 1 || s.Connections > 32 {
		return errors.New("connections must be 1 to 32")
	}
	if s.MaxActive < 1 || s.MaxActive > 10 {
		return errors.New("downloads at once must be 1 to 10")
	}
	if s.SeedRatio < 0 || s.SeedRatio > 100 || s.SeedRatio != s.SeedRatio {
		return errors.New("share ratio must be 0 to 100")
	}
	if s.SpeedLimitKB < 0 || s.SpeedLimitKB > 10_000_000 {
		return errors.New("speed limit must be 0 (no limit) to 10000000 KB/s")
	}
	if s.Schedule {
		from, err1 := time.Parse("15:04", s.From)
		to, err2 := time.Parse("15:04", s.To)
		if err1 != nil || err2 != nil {
			return errors.New("schedule times must look like 01:30")
		}
		if from.Equal(to) {
			return errors.New("schedule start and end can't be the same time")
		}
	}
	seen := map[int]bool{}
	for _, d := range s.Days {
		if d < 0 || d > 6 || seen[d] {
			return errors.New("bad schedule day")
		}
		seen[d] = true
	}
	if _, err := engine.ProxyFunc(s.Proxy); err != nil {
		return err
	}
	if !filepath.IsAbs(s.Dir) {
		return errors.New("download folder must be a full path")
	}
	return os.MkdirAll(s.Dir, 0o755)
}

// inWindow reports whether now is inside the schedule. Windows past midnight (23:00-07:00) work.
func (s *Settings) inWindow(now time.Time) bool {
	if !s.Schedule {
		return true
	}
	from, _ := time.Parse("15:04", s.From)
	to, _ := time.Parse("15:04", s.To)
	cur := now.Hour()*60 + now.Minute()
	f, t := from.Hour()*60+from.Minute(), to.Hour()*60+to.Minute()
	day := now.Weekday()
	var in bool
	if f < t {
		in = cur >= f && cur < t
	} else {
		in = cur >= f || cur < t
		if cur < t {
			day = (day + 6) % 7 // 02:00 in a 23:00-07:00 window belongs to the night that started yesterday
		}
	}
	return in && s.onDay(day)
}

func (s *Settings) onDay(d time.Weekday) bool {
	if len(s.Days) == 0 {
		return true
	}
	for _, x := range s.Days {
		if time.Weekday(x) == d {
			return true
		}
	}
	return false
}

// category is the subfolder a file goes to when sorting by type is on ("" = main folder).
func category(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".mkv", ".avi", ".mov", ".webm", ".wmv", ".flv", ".m4v", ".mpg", ".mpeg", ".3gp", ".ts":
		return "Video"
	case ".mp3", ".flac", ".wav", ".aac", ".m4a", ".ogg", ".opus", ".wma":
		return "Music"
	case ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".txt", ".rtf", ".odt", ".ods", ".epub", ".csv":
		return "Documents"
	case ".exe", ".msi", ".msix", ".appx", ".apk", ".dmg", ".pkg", ".deb", ".rpm", ".appimage":
		return "Programs"
	case ".zip", ".rar", ".7z", ".tar", ".gz", ".tgz", ".xz", ".bz2", ".zst", ".iso", ".img":
		return "Compressed"
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".svg", ".heic", ".tif", ".tiff":
		return "Images"
	}
	return ""
}

// limiterBurst is big enough for one engine read and for the torrent client's requests.
const limiterBurst = 256 << 10

func (m *Manager) applyLimitLocked() {
	if m.settings.SpeedLimitKB == 0 {
		m.limiter.SetLimit(rate.Inf)
	} else {
		m.limiter.SetLimit(rate.Limit(m.settings.SpeedLimitKB * 1024))
	}
}

// Manager owns the list. All methods are safe to call from any goroutine.
type Manager struct {
	dataDir  string
	client   *http.Client
	mu       sync.Mutex
	items    []*Item
	settings Settings
	tc       *torrent.Client         // started on first torrent
	pc       storage.PieceCompletion // which torrent pieces are verified; shared by all torrents
	limiter  *rate.Limiter           // shared by every download, HTTP and torrent
	wg       sync.WaitGroup
	closed   bool
	stop     chan struct{} // ends the schedule watcher
	now      func() time.Time

	afterAll string    // "", "sleep" or "shutdown": what to do once everything has finished
	powerAt  time.Time // when the countdown for afterAll ends; zero = no countdown

	// OnFinished is called (in its own goroutine) when a download finishes or fails for good.
	OnFinished func(Item)
	// OnPower carries out "sleep" or "shutdown". Nil disables the feature.
	OnPower func(action string) error
	// OnPending is called (in its own goroutine) when a download waits for the user's OK,
	// so the app can bring its window forward.
	OnPending func(Item)
}

// powerDelay is the countdown before sleep/shutdown, so the user can cancel.
var powerDelay = 60 * time.Second

// New loads the list and settings from dataDir and resumes unfinished downloads.
func New(dataDir string) (*Manager, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	m := &Manager{
		dataDir:  dataDir,
		settings: Settings{Dir: filepath.Join(home, "Downloads"), Connections: 8, MaxActive: 3, From: "01:00", To: "07:00"},
		limiter:  rate.NewLimiter(rate.Inf, limiterBurst),
		stop:     make(chan struct{}),
		now:      time.Now,
	}
	if err := readJSON(filepath.Join(dataDir, "settings.json"), &m.settings); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dataDir, "downloads.json"), &m.items); err != nil {
		return nil, err
	}
	client, err := engine.NewClient(m.settings.Proxy)
	if err != nil {
		log.Printf("proxy setting %q is invalid (%v); using the system proxy", m.settings.Proxy, err)
		m.settings.Proxy = ""
		client, _ = engine.NewClient("")
	}
	m.client = client
	for _, it := range m.items {
		if it.Status == Running || it.Status == Queued {
			switch {
			case m.settings.ResumeOnStart || m.settings.Schedule:
				it.Status = Queued // continue now, or when the schedule window opens
			default:
				it.Status = Paused // nothing starts by itself: the user presses Start
			}
		}
		it.Speed = 0
		if it.Auth != "" {
			if h, err := openHeader(it.Auth); err == nil {
				it.header = h
			} else {
				log.Printf("download %s: saved login can't be read (%v); it will download without it", it.ID, err)
				it.Auth = ""
			}
		}
	}
	m.mu.Lock()
	m.applyLimitLocked()
	m.schedule()
	m.mu.Unlock()
	go m.watchSchedule()
	return m, nil
}

// watchSchedule starts queued downloads when the time window opens and stops them when it closes.
func (m *Manager) watchSchedule() {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			m.checkSchedule()
		}
	}
}

func (m *Manager) checkSchedule() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checkScheduleLocked()
}

func (m *Manager) checkScheduleLocked() {
	if m.settings.inWindow(m.now()) {
		m.schedule()
		return
	}
	for _, it := range m.items {
		if it.Status == Running && it.cancel != nil {
			it.Status, it.Speed = Queued, 0 // back in line for the next window
			it.cancel()
		}
		if it.Status == Seeding && it.cancel != nil {
			it.Status, it.Speed = Done, 0 // sharing uses the connection too: stop it outside the window
			it.cancel()
		}
	}
	m.saveLocked()
}

// WaitingForSchedule is true when downloads are held until the schedule window opens.
func (m *Manager) WaitingForSchedule() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.settings.inWindow(m.now())
}

func readJSON(p string, v any) error {
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		// Keep the broken file for the user instead of silently wiping their list.
		os.Rename(p, p+".broken")
		log.Printf("%s was unreadable (%v); saved as %s.broken and started fresh", p, err, p)
	}
	return nil
}

func writeJSON(p string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// saveLocked writes the list. Caller holds m.mu.
func (m *Manager) saveLocked() {
	if err := writeJSON(filepath.Join(m.dataDir, "downloads.json"), m.items); err != nil {
		log.Printf("saving download list: %v", err)
	}
}

// List returns a copy of every item, newest first.
func (m *Manager) List() []Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Item, 0, len(m.items))
	for i := len(m.items) - 1; i >= 0; i-- {
		it := *m.items[i]
		it.Torrent, it.Auth = nil, "" // big, or secret: the window needs neither
		if it.Status == Pending {
			it.Warnings, _ = risks(&it, it.Name)
		}
		out = append(out, it)
	}
	return out
}

func (m *Manager) Settings() Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings
}

func (m *Manager) SetSettings(s Settings) error {
	s.Dir = filepath.Clean(s.Dir)
	s.Proxy = strings.TrimSpace(s.Proxy)
	if err := s.validate(); err != nil {
		return err
	}
	client, err := engine.NewClient(s.Proxy)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.Proxy != m.settings.Proxy {
		m.client = client // new downloads use it; running ones finish on the old one
	}
	m.settings = s
	m.applyLimitLocked()
	m.checkScheduleLocked()
	return writeJSON(filepath.Join(m.dataDir, "settings.json"), s)
}

// Add queues a link straight away: http(s), magnet, or a video page. header may carry
// Cookie and Referer.
func (m *Manager) Add(link string, header http.Header) (Item, error) {
	return m.add(link, header, false)
}

// Ask adds a link like Add, but (unless the user turned it off) it waits in the list as
// Pending until the user confirms name, folder and options in the download dialog.
func (m *Manager) Ask(link string, header http.Header) (Item, error) {
	return m.add(link, header, true)
}

func (m *Manager) add(link string, header http.Header, ask bool) (Item, error) {
	link = strings.TrimSpace(link)
	if len(link) > 8192 {
		return Item{}, errors.New("link is too long")
	}
	if m.hasActive(link) {
		return Item{}, ErrDuplicate
	}
	it := &Item{ID: newID(), URL: link, Status: Queued, Added: time.Now(), Size: -1, header: header}
	if len(header) > 0 {
		it.Auth = sealHeader(header) // "" if encryption isn't available: then memory only
	}
	switch {
	case strings.HasPrefix(link, "magnet:"):
		mag, err := metainfo.ParseMagnetUri(link)
		if err != nil {
			return Item{}, fmt.Errorf("bad magnet link: %w", err)
		}
		it.Kind, it.Name, it.Hash = KindTorrent, "magnet link (getting info...)", mag.InfoHash.HexString()
	default:
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Item{}, errors.New("only http, https and magnet links are supported")
		}
		it.Kind, it.Name = KindHTTP, engine.SafeName(filepath.Base(u.Path))
		if video.IsVideoPage(link) {
			it.Kind, it.Name = KindVideo, "Video: "+u.Hostname()+" (getting title...)"
		}
		if strings.HasSuffix(strings.ToLower(u.Path), ".torrent") {
			data, err := m.fetchTorrentFile(link, header)
			if err != nil {
				return Item{}, err
			}
			return m.addTorrent(data, ask)
		}
	}
	return m.insert(it, ask)
}

// AddTorrentFile queues the contents of a .torrent file straight away.
func (m *Manager) AddTorrentFile(data []byte) (Item, error) { return m.addTorrent(data, false) }

// AskTorrentFile adds a .torrent file through the download dialog (see Ask).
func (m *Manager) AskTorrentFile(data []byte) (Item, error) { return m.addTorrent(data, true) }

func (m *Manager) addTorrent(data []byte, ask bool) (Item, error) {
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return Item{}, fmt.Errorf("not a valid .torrent file: %w", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return Item{}, fmt.Errorf("not a valid .torrent file: %w", err)
	}
	it := &Item{ID: newID(), Kind: KindTorrent, Torrent: data, Name: engine.SafeName(info.BestName()),
		Size: info.TotalLength(), Status: Queued, Added: time.Now(), Hash: mi.HashInfoBytes().HexString()}
	for _, f := range info.UpvertedFiles() {
		if name := filepath.Base(f.DisplayPath(&info)); isProgram(name) && len(it.Programs) < 3 {
			it.Programs = append(it.Programs, engine.SafeName(name))
		}
	}
	return m.insert(it, ask)
}

func (m *Manager) fetchTorrentFile(link string, header http.Header) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("User-Agent", engine.UserAgent)
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("getting .torrent file: server returned %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxTorrentFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxTorrentFile {
		return nil, errors.New(".torrent file is too big")
	}
	return data, nil
}

// MaxTorrentFile is the largest .torrent file accepted.
const MaxTorrentFile = 10 << 20

// insert adds it unless the same link or torrent is already active. The check happens under
// the lock, so two adds at the same moment (e.g. a double click) can't both get in.
func (m *Manager) insert(it *Item, ask bool) (Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeLocked(it.URL, it.Hash) {
		return Item{}, ErrDuplicate
	}
	if _, sure := risks(it, it.Name); ask && (sure || !m.settings.SkipAddDialog) {
		it.Status = Pending // risky ones always ask, even with the dialog turned off
	}
	m.items = append(m.items, it)
	m.saveLocked()
	m.schedule()
	if it.Status == Pending {
		go m.describe(it)
		if m.OnPending != nil {
			go m.OnPending(*it)
		}
	}
	return *it, nil
}

// describe fills in a pending download's real name and size (asking the server or yt-dlp),
// so the download dialog shows them while the user decides.
func (m *Manager) describe(it *Item) {
	defer func() {
		if r := recover(); r != nil { // only the name and size are missing then
			log.Printf("describe %s crashed: %v\n%s", it.ID, r, debug.Stack())
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	m.mu.Lock()
	kind, link, header, ytdlp := it.Kind, it.URL, it.header, m.settings.YtDlp
	m.mu.Unlock()
	switch kind {
	case KindHTTP:
		if info, err := engine.Probe(ctx, m.httpClient(), link, header); err == nil && !info.WebPage {
			m.mu.Lock()
			if it.Status == Pending {
				it.Name, it.Size = info.Name, info.Size
			}
			m.mu.Unlock()
		}
	case KindVideo:
		if exe, err := video.Find(ytdlp); err == nil {
			if title, err := video.Probe(ctx, exe, link); err == nil && title != "" {
				m.mu.Lock()
				if it.Status == Pending {
					it.Name = engine.SafeName(title)
				}
				m.mu.Unlock()
			}
		}
	}
}

// Choice is what the user decided in the download dialog.
type Choice struct {
	Name    string `json:"name"`    // file name ("" = keep the suggested one)
	Dir     string `json:"dir"`     // folder ("" = the download folder)
	LimitKB int64  `json:"limitKB"` // speed cap for this download, 0 = none
	SHA256  string `json:"sha256"`  // expected checksum, "" = don't check
	Start   bool   `json:"start"`   // start now, or keep it paused for later
	Sure    bool   `json:"sure"`    // the user saw the risks and wants it anyway
}

// Confirm applies the download dialog to a pending download and starts or parks it.
func (m *Manager) Confirm(id string, c Choice) error {
	c.Name, c.Dir, c.SHA256 = strings.TrimSpace(c.Name), strings.TrimSpace(c.Dir), strings.ToLower(strings.TrimSpace(c.SHA256))
	if c.LimitKB < 0 || c.LimitKB > 10_000_000 {
		return errors.New("speed limit must be 0 (no limit) to 10000000 KB/s")
	}
	if c.SHA256 != "" && !isSHA256(c.SHA256) {
		return errors.New("a SHA-256 checksum is 64 characters of 0-9 and a-f")
	}
	if c.Dir != "" {
		if !filepath.IsAbs(c.Dir) {
			return errors.New("the folder must be a full path")
		}
		if err := os.MkdirAll(c.Dir, 0o755); err != nil {
			return fmt.Errorf("can't use that folder: %w", err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	it := m.find(id)
	if it == nil {
		return ErrNotFound
	}
	if it.Status != Pending {
		return errors.New("this download was already started")
	}
	name := it.Name
	if c.Name != "" {
		name = engine.SafeName(c.Name)
	}
	if warnings, sure := risks(it, name); sure && !c.Sure {
		return &RiskError{warnings}
	}
	it.LimitKB, it.SHA256 = c.LimitKB, c.SHA256
	switch it.Kind {
	case KindHTTP:
		dir := c.Dir
		if dir == "" {
			dir = m.dirForLocked(name)
		}
		it.Name, it.Path = name, m.freePathInLocked(dir, name)
	default: // torrents and videos: the folder; their files are named by the torrent / the video
		if c.Dir != "" {
			it.Dir = c.Dir
		}
	}
	it.Status = Paused
	if c.Start {
		it.Status = Queued
	}
	m.saveLocked()
	m.schedule()
	return nil
}

func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func fileSHA256(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// runVideo downloads a video page with yt-dlp.
func (m *Manager) runVideo(ctx context.Context, it *Item) error {
	m.mu.Lock()
	ytdlp, dir, header := m.settings.YtDlp, it.Dir, it.header
	if dir == "" {
		dir = m.settings.Dir
		if m.settings.Categories {
			dir = filepath.Join(dir, "Video")
		}
		it.Dir = dir
	}
	limit := m.settings.SpeedLimitKB * 1024
	if it.LimitKB > 0 && (limit == 0 || it.LimitKB*1024 < limit) {
		limit = it.LimitKB * 1024
	}
	m.mu.Unlock()

	if path, ok := m.fetched(it); ok {
		return m.afterDownload(ctx, it, path)
	}
	exe, err := video.Find(ytdlp)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("can't use the download folder %s: %w", dir, err)
	}
	path, err := video.Download(ctx, video.Options{
		YtDlp: exe, URL: it.URL, Dir: dir, Cookie: header.Get("Cookie"), LimitBytes: limit,
		OnTitle: func(title string) {
			m.mu.Lock()
			it.Name = engine.SafeName(title)
			m.mu.Unlock()
		},
		OnProgress: func(done, size, speed int64) { m.progress(it, done, size, speed) },
	})
	if err != nil {
		return err
	}
	m.mu.Lock()
	it.Path, it.Name = path, filepath.Base(path)
	if fi, err := os.Stat(path); err == nil {
		it.Size, it.Done = fi.Size(), fi.Size()
	}
	m.mu.Unlock()
	return m.afterDownload(ctx, it, path)
}

// activeLocked reports whether an unfinished item has this link or torrent hash.
// Two items for one torrent would share it inside the torrent client and break each other.
func (m *Manager) activeLocked(link, hash string) bool {
	for _, x := range m.items {
		if x.Status == Done {
			continue
		}
		if (link != "" && x.URL == link) || (hash != "" && strings.EqualFold(x.Hash, hash)) {
			return true
		}
	}
	return false
}

// sealHeader encrypts the browser's Cookie/Referer for saving; "" when it can't.
func sealHeader(h http.Header) string {
	plain, err := json.Marshal(h)
	if err != nil {
		return ""
	}
	sealed, err := protect(plain)
	if err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(sealed)
}

func openHeader(s string) (http.Header, error) {
	sealed, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	plain, err := unprotect(sealed)
	if err != nil {
		return nil, err
	}
	var h http.Header
	return h, json.Unmarshal(plain, &h)
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *Manager) find(id string) *Item {
	for _, it := range m.items {
		if it.ID == id {
			return it
		}
	}
	return nil
}

var ErrNotFound = errors.New("no such download")

func (m *Manager) Pause(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	it := m.find(id)
	if it == nil {
		return ErrNotFound
	}
	if it.Status == Seeding { // "pause" on a sharing torrent = stop sharing; it's already done
		if it.cancel != nil {
			it.cancel()
		}
		it.Status, it.Speed = Done, 0
		m.saveLocked()
		return nil
	}
	if it.Status == Running || it.Status == Queued {
		if it.cancel != nil {
			it.cancel()
		}
		it.Status, it.Speed = Paused, 0
		m.saveLocked()
		m.schedule()
	}
	return nil
}

func (m *Manager) Resume(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	it := m.find(id)
	if it == nil {
		return ErrNotFound
	}
	if it.Blocked {
		return ErrBlocked
	}
	if it.Status == Paused || it.Status == Failed {
		it.Status, it.Error = Queued, ""
		it.retries, it.retryAt = 0, time.Time{} // a manual resume starts the retry count over
		m.saveLocked()
		m.schedule()
	}
	return nil
}

// PauseAll pauses every download that is running or waiting, and stops sharing torrents.
func (m *Manager) PauseAll() {
	for _, id := range m.ids(func(it *Item) bool {
		return it.Status == Running || it.Status == Queued || it.Status == Seeding
	}) {
		m.Pause(id)
	}
}

// ResumeAll starts every paused or failed download again.
func (m *Manager) ResumeAll() {
	for _, id := range m.ids(func(it *Item) bool { return (it.Status == Paused || it.Status == Failed) && !it.Blocked }) {
		m.Resume(id)
	}
}

// RemoveAll takes items off the list: only finished ones, or all of them. Files on disk
// are kept; only our unfinished .part files are cleaned up, as with a single remove.
func (m *Manager) RemoveAll(finishedOnly bool) error {
	var errs []error
	for _, id := range m.ids(func(it *Item) bool { return !finishedOnly || it.Status == Done }) {
		if err := m.Remove(id, false); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ids lists the items matching keep, so bulk actions don't hold the lock while they run.
func (m *Manager) ids(keep func(*Item) bool) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, it := range m.items {
		if keep(it) {
			out = append(out, it.ID)
		}
	}
	return out
}

// Remove takes an item off the list. With deleteFiles it also deletes what it downloaded.
func (m *Manager) Remove(id string, deleteFiles bool) error {
	m.mu.Lock()
	it := m.find(id)
	if it == nil {
		m.mu.Unlock()
		return ErrNotFound
	}
	if it.cancel != nil {
		it.cancel()
	}
	running := it.done
	for i, x := range m.items {
		if x == it {
			m.items = append(m.items[:i], m.items[i+1:]...)
			break
		}
	}
	m.saveLocked()
	m.schedule()
	m.mu.Unlock()

	if running != nil {
		// Files are still open until the download stops, and Windows can't delete open files.
		select {
		case <-running:
		case <-time.After(15 * time.Second):
			return errors.New("download is taking too long to stop; files were not deleted")
		}
	}
	if it.Path == "" {
		return nil
	}
	// Our own temp files always go; they're useless without the list entry.
	os.Remove(it.Path + ".part")
	os.Remove(it.Path + ".state.json")
	if !deleteFiles {
		return nil
	}
	// Only delete inside the download folder, never a path that escaped it.
	if !m.insideDownloads(it.Path, it.Dir) {
		return errors.New("file is outside the download folder; not deleting it")
	}
	if it.Kind == KindTorrent {
		return os.RemoveAll(it.Path)
	}
	if err := os.Remove(it.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// insideDownloads is true when p is inside the download folder, or the folder this
// download was saved to (own: a torrent keeps its folder even if the setting changed).
func (m *Manager) insideDownloads(p, own string) bool {
	m.mu.Lock()
	dirs := []string{m.settings.Dir, own}
	m.mu.Unlock()
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		rel, err := filepath.Rel(dir, p)
		if err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			return true
		}
	}
	return false
}

// TorrentStats sums the running torrents: bytes uploaded to other people so far, and how
// many peers they're connected to. Both are 0 when no torrent has run.
func (m *Manager) TorrentStats() (uploaded int64, peers int) {
	m.mu.Lock()
	tc := m.tc
	m.mu.Unlock()
	if tc == nil {
		return 0, 0
	}
	for _, t := range tc.Torrents() {
		s := t.Stats()
		uploaded += s.BytesWrittenData.Int64()
		peers += s.ActivePeers
	}
	return uploaded, peers
}

// FinishedPath returns a finished download's file (or folder), for "open file".
func (m *Manager) FinishedPath(id string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it := m.find(id)
	if it == nil {
		return "", ErrNotFound
	}
	if it.Status != Done || it.Path == "" {
		return "", errors.New("the download hasn't finished yet")
	}
	if _, err := os.Stat(it.Path); err != nil {
		return "", errors.New("the file was moved or deleted")
	}
	return it.Path, nil
}

// Path returns where an item's files are, for "open folder".
func (m *Manager) Path(id string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	it := m.find(id)
	if it == nil {
		return "", ErrNotFound
	}
	return it.Path, nil
}

// schedule starts queued items while there's room. Caller holds m.mu.
func (m *Manager) schedule() {
	if m.closed || !m.settings.inWindow(m.now()) {
		return
	}
	active := 0
	for _, it := range m.items {
		if it.Status == Running {
			active++
		}
	}
	now := m.now()
	for _, it := range m.items {
		if active >= m.settings.MaxActive {
			return
		}
		// !it.running: after a quick pause+resume the old run may still be closing its files.
		// It calls schedule when it ends, and this item starts then.
		if it.Status == Queued && !it.running && !now.Before(it.retryAt) {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			it.Status, it.cancel, it.done, it.running = Running, cancel, done, true
			if it.retries == 0 {
				it.Error = ""
			}
			active++
			m.wg.Add(1)
			go m.run(ctx, it, done)
		}
	}
}

func (m *Manager) run(ctx context.Context, it *Item, done chan struct{}) {
	defer m.wg.Done()
	var err error
	func() {
		// A bug in one download must not take the whole app down.
		defer func() {
			if r := recover(); r != nil {
				log.Printf("download %s crashed: %v\n%s", it.ID, r, debug.Stack())
				err = fmt.Errorf("internal error: %v", r)
			}
		}()
		switch it.Kind {
		case KindTorrent:
			err = m.runTorrent(ctx, it)
		case KindVideo:
			err = m.runVideo(ctx, it)
		default:
			err = m.runHTTP(ctx, it)
		}
	}()

	if antivirusError(err) {
		err = ErrThreat
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	defer close(done) // this run's own channel, never a newer run's
	it.cancel, it.Speed, it.running = nil, 0, false
	switch {
	case ctx.Err() != nil:
		// Paused, removed or app closing: whoever cancelled already set the status.
	case err != nil && transient(err) && it.retries < maxRetries:
		it.retries++
		log.Printf("download %s (%s) failed, retry %d: %v", it.ID, it.URL, it.retries, err)
		delay := retryDelay(it.retries)
		it.Status, it.retryAt = Queued, m.now().Add(delay)
		time.AfterFunc(delay, m.checkSchedule)
		it.Error = fmt.Sprintf("%s Retrying automatically (%d of %d)...", friendly(err), it.retries, maxRetries)
	case err != nil:
		log.Printf("download %s (%s) failed: %v", it.ID, it.URL, err)
		it.Status, it.Error, it.Blocked = Failed, friendly(err), blocks(err)
	case it.Status == Seeding:
		// Finished sharing. It was marked, announced and counted as done when it finished downloading.
		it.Status = Done
	default:
		it.Status, it.Done, it.Error, it.retries = Done, max(it.Size, it.Done), "", 0
		it.Auth, it.header = "", nil // the login is no longer needed: don't keep it
		if m.OnFinished != nil {
			go m.OnFinished(*it)
		}
	}
	if it.Status == Failed && ctx.Err() == nil && m.OnFinished != nil {
		go m.OnFinished(*it)
	}
	m.saveLocked()
	m.schedule()
	m.checkAfterAllLocked()
}

// transient is true for problems that often fix themselves: a dropped connection, being
// offline for a moment, or a busy server. Those are retried automatically.
func transient(err error) bool {
	var te *video.TemporaryError
	if errors.As(err, &te) {
		return true // a video site's momentary 403 / timeout
	}
	var se *engine.StatusError
	if errors.As(err, &se) {
		return se.Code >= 500 || se.Code == http.StatusTooManyRequests || se.Code == http.StatusRequestTimeout
	}
	if errors.Is(err, engine.ErrWebPage) || errors.Is(err, engine.ErrNoSpace) ||
		errors.Is(err, engine.ErrInsecureRedirect) || diskFull(err) || errors.Is(err, os.ErrPermission) {
		return false
	}
	var nerr net.Error
	return errors.As(err, &nerr) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, engine.ErrStalled) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED)
}

// friendly turns network errors into something a non-programmer understands.
// The full error still goes to app.log.
func friendly(err error) string {
	var dns *net.DNSError
	var nerr net.Error
	var uerr *url.Error
	var se *engine.StatusError
	switch {
	case errors.As(err, &se):
		switch {
		case se.Code == http.StatusNotFound || se.Code == http.StatusGone:
			return fmt.Sprintf("The file isn't on the server anymore (%d). The link may have expired.", se.Code)
		case se.Code == http.StatusForbidden || se.Code == http.StatusUnauthorized:
			return fmt.Sprintf("The server refused access (%d). The link may have expired or need a login: try starting it from your browser.", se.Code)
		case se.Code >= 500:
			return fmt.Sprintf("The server is having problems (%d).", se.Code)
		}
		return "The server said: " + se.Status
	case errors.As(err, &dns):
		return "Can't find the server " + dns.Name + ". Check the link and your internet."
	case errors.Is(err, syscall.ECONNREFUSED):
		return "The server refused the connection."
	case errors.As(err, &nerr) && nerr.Timeout():
		return "The server didn't respond in time. Try again later."
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET):
		return "The connection kept dropping. Press resume to continue where it stopped."
	case diskFull(err):
		return "The disk is full. Free up some space, then press resume: nothing downloaded so far is lost."
	case errors.Is(err, os.ErrPermission):
		return "No permission to write to the download folder."
	case errors.Is(err, engine.ErrNoSpace), errors.Is(err, engine.ErrWebPage), errors.Is(err, engine.ErrInsecureRedirect),
		blocks(err), errors.Is(err, video.ErrNoYtDlp):
		return capitalize(err.Error())
	case errors.As(err, &uerr):
		return uerr.Err.Error() // drop the `Get "https://...":` prefix, the link is already shown
	}
	return err.Error()
}

// diskFull matches "disk full" on Windows (ERROR_DISK_FULL, ERROR_HANDLE_DISK_FULL) and elsewhere.
func diskFull(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == 112 || errno == 39 || errno == syscall.ENOSPC
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (m *Manager) progress(it *Item, done, size, speed int64) {
	m.mu.Lock()
	it.Done, it.Size, it.Speed = done, size, speed
	m.mu.Unlock()
}

func (m *Manager) runHTTP(ctx context.Context, it *Item) error {
	if path, ok := m.fetched(it); ok {
		return m.afterDownload(ctx, it, path)
	}
	m.mu.Lock()
	path, header, conns, client := it.Path, it.header, m.settings.Connections, m.client
	var itemLimiter *rate.Limiter
	if it.LimitKB > 0 {
		itemLimiter = rate.NewLimiter(rate.Limit(it.LimitKB*1024), limiterBurst)
	}
	m.mu.Unlock()

	if path == "" {
		info, err := engine.Probe(ctx, client, it.URL, header)
		if err != nil {
			return err
		}
		if info.WebPage {
			return engine.ErrWebPage
		}
		m.mu.Lock()
		it.Name = info.Name
		it.Path = m.freePathLocked(info.Name)
		it.Size = info.Size
		path = it.Path
		m.saveLocked()
		m.mu.Unlock()
	}
	// The folder (or its category subfolder) may have been deleted, or be on a drive that
	// was unplugged, since it was chosen.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("can't use the download folder %s: %w", filepath.Dir(path), err)
	}
	final, err := engine.Download(ctx, client, engine.Options{
		URL: it.URL, Path: path, Connections: conns, Header: header, Limiter: m.limiter, ItemLimiter: itemLimiter,
		OnProgress: func(done, size, speed int64) { m.progress(it, done, size, speed) },
	})
	if err != nil {
		return err
	}
	if final != path {
		m.mu.Lock()
		it.Path, it.Name = final, filepath.Base(final)
		m.mu.Unlock()
	}
	return m.afterDownload(ctx, it, final)
}

var ErrDuplicate = errors.New("this link is already in your list")

// Check makes sure a link is a downloadable file before the browser hands it over, so the
// browser's own download is only cancelled when the app can really take it.
func (m *Manager) Check(ctx context.Context, link string, header http.Header) error {
	if m.hasActive(link) {
		return ErrDuplicate
	}
	if len(link) > 8192 {
		return errors.New("link is too long")
	}
	if strings.HasPrefix(link, "magnet:") || video.IsVideoPage(link) {
		return nil // nothing to probe: the torrent network / yt-dlp handle these
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	info, err := engine.Probe(ctx, m.httpClient(), link, header)
	if err != nil {
		return errors.New(friendly(err))
	}
	if info.WebPage && !strings.HasSuffix(strings.ToLower(link), ".torrent") {
		return engine.ErrWebPage
	}
	return nil
}

func (m *Manager) httpClient() *http.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.client
}

// Refresh gives a paused or failed download a new link (when the old one expired) and
// continues where it stopped. The new link must serve a file of the same size.
func (m *Manager) Refresh(ctx context.Context, id, newURL string) error {
	newURL = strings.TrimSpace(newURL)
	u, err := url.Parse(newURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(newURL) > 8192 {
		return errors.New("the new link must be an http or https link")
	}
	m.mu.Lock()
	it := m.find(id)
	if it == nil {
		m.mu.Unlock()
		return ErrNotFound
	}
	if it.Kind != KindHTTP || it.Status == Done || it.Fetched {
		m.mu.Unlock()
		return errors.New("only unfinished normal downloads can get a new link")
	}
	if m.activeLocked(newURL, "") {
		m.mu.Unlock()
		return ErrDuplicate
	}
	path, size, header, client := it.Path, it.Size, it.header, m.client
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	info, err := engine.Probe(ctx, client, newURL, header)
	if err != nil {
		return errors.New(friendly(err))
	}
	if info.WebPage {
		return engine.ErrWebPage
	}
	if path != "" && size > 0 {
		if info.Size != size {
			return fmt.Errorf("the new link is a different file (%s, but this download is %s)",
				engine.Human(info.Size), engine.Human(size))
		}
		if !info.Ranges {
			return errors.New("the new link's server can't continue a download, so it would start over")
		}
	}

	// Stop it (if running) and wait, so nothing is writing while progress is moved over.
	if err := m.Pause(id); err != nil {
		return err
	}
	m.mu.Lock()
	running := it.done
	busy := it.running
	m.mu.Unlock()
	if busy && running != nil {
		select {
		case <-running:
		case <-time.After(15 * time.Second):
			return errors.New("download is taking too long to stop; try again")
		}
	}
	if path != "" {
		if err := engine.Retarget(path, newURL, info.Validator); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	it.URL, it.Status, it.Error, it.retries, it.retryAt = newURL, Queued, "", 0, time.Time{}
	m.saveLocked()
	m.schedule()
	return nil
}

// SetAfterAll chooses what happens once every download has finished: "", "sleep" or "shutdown".
// It applies once, then resets.
func (m *Manager) SetAfterAll(action string) error {
	switch action {
	case "", "sleep", "shutdown":
	default:
		return errors.New("unknown action")
	}
	if action != "" && m.OnPower == nil {
		return errors.New("not supported on this system")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.afterAll, m.powerAt = action, time.Time{}
	return nil
}

// Power reports the chosen after-all action and, during the countdown, when it happens.
func (m *Manager) Power() (string, time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.afterAll, m.powerAt
}

// checkAfterAllLocked starts the sleep/shutdown countdown when nothing is left to download.
// Caller holds m.mu.
func (m *Manager) checkAfterAllLocked() {
	if m.afterAll == "" || !m.powerAt.IsZero() || m.closed {
		return
	}
	for _, it := range m.items {
		if it.Status == Running || it.Status == Queued {
			return
		}
	}
	action := m.afterAll
	m.powerAt = m.now().Add(powerDelay)
	time.AfterFunc(powerDelay, func() {
		m.mu.Lock()
		cancelled := m.afterAll != action || m.powerAt.IsZero()
		m.afterAll, m.powerAt = "", time.Time{}
		m.mu.Unlock()
		if cancelled {
			return
		}
		log.Printf("all downloads finished: %s", action)
		if err := m.OnPower(action); err != nil {
			log.Printf("%s failed: %v", action, err)
		}
	})
}

// batchPart matches one [001-100] or [a-z] range in a batch link.
var batchPart = regexp.MustCompile(`\[(\d+)-(\d+)\]|\[([a-z])-([a-z])\]|\[([A-Z])-([A-Z])\]`)

// MaxBatch is the most links one pattern may produce.
const MaxBatch = 1000

// ExpandBatch turns "https://x.com/photo[001-100].jpg" into the 100 links it stands for.
// Ranges are only read after the host, so IPv6 addresses like [::1] are left alone.
// The number of digits in the start (001) sets the zero padding.
func ExpandBatch(link string) ([]string, error) {
	i := strings.Index(link, "://")
	if i < 0 {
		return nil, errors.New("not a link")
	}
	slash := strings.Index(link[i+3:], "/")
	if slash < 0 {
		return nil, errors.New("no pattern like [1-10] after the site name")
	}
	head, rest := link[:i+3+slash], link[i+3+slash:]
	locs := batchPart.FindAllStringSubmatchIndex(rest, -1)
	if len(locs) == 0 {
		return nil, errors.New("no pattern like [1-10] in the link")
	}
	out := []string{head}
	prev := 0
	for _, loc := range locs {
		lit := rest[prev:loc[0]]
		var values []string
		switch {
		case loc[2] >= 0: // numbers
			a, b := rest[loc[2]:loc[3]], rest[loc[4]:loc[5]]
			from, err1 := strconv.Atoi(a)
			to, err2 := strconv.Atoi(b)
			if err1 != nil || err2 != nil || from > to {
				return nil, fmt.Errorf("bad range [%s-%s]", a, b)
			}
			if to-from+1 > MaxBatch {
				return nil, fmt.Errorf("a pattern can make at most %d links", MaxBatch)
			}
			for n := from; n <= to; n++ {
				values = append(values, fmt.Sprintf("%0*d", len(a), n))
			}
		default: // letters: groups 3-4 are [a-z], groups 5-6 are [A-Z]
			g := 6
			if loc[6] < 0 {
				g = 10
			}
			a, b := rest[loc[g]], rest[loc[g+2]]
			if a > b {
				return nil, fmt.Errorf("bad range [%c-%c]", a, b)
			}
			for c := a; c <= b; c++ {
				values = append(values, string(c))
			}
		}
		if len(out)*len(values) > MaxBatch {
			return nil, fmt.Errorf("a pattern can make at most %d links", MaxBatch)
		}
		next := make([]string, 0, len(out)*len(values))
		for _, o := range out {
			for _, v := range values {
				next = append(next, o+lit+v)
			}
		}
		out = next
		prev = loc[1]
	}
	for j := range out {
		out[j] += rest[prev:]
	}
	return out, nil
}

// hasActive reports whether link is in the list and not finished.
func (m *Manager) hasActive(link string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeLocked(link, "")
}

// freePathLocked picks a file name in the download folder that neither an existing file
// nor another download is using, so nothing gets overwritten. Caller holds m.mu.
func (m *Manager) freePathLocked(name string) string {
	return m.freePathInLocked(m.dirForLocked(name), name)
}

// dirForLocked is the download folder, or its category subfolder when sorting is on.
func (m *Manager) dirForLocked(name string) string {
	dir := m.settings.Dir
	if m.settings.Categories {
		if c := category(name); c != "" {
			dir = filepath.Join(dir, c)
		}
	}
	return dir
}

// freePathInLocked picks a name in dir no file or other download is using. Caller holds m.mu.
func (m *Manager) freePathInLocked(dir, name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; ; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		p := filepath.Join(dir, n)
		if m.pathTakenLocked(p) {
			continue
		}
		return p
	}
}

func (m *Manager) pathTakenLocked(p string) bool {
	for _, it := range m.items {
		if strings.EqualFold(it.Path, p) {
			return true
		}
	}
	for _, q := range []string{p, p + ".part"} {
		if _, err := os.Lstat(q); err == nil {
			return true
		}
	}
	return false
}

// keepOpen shares one piece-completion database between every torrent's storage: the
// storage's Close would otherwise close it for all of them.
type keepOpen struct{ storage.PieceCompletion }

func (keepOpen) Close() error { return nil }

func (m *Manager) torrentClient() (*torrent.Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tc != nil {
		return m.tc, nil
	}
	completion, err := storage.NewBoltPieceCompletion(m.dataDir)
	if err != nil {
		return nil, fmt.Errorf("torrent: %w", err)
	}
	cfg := torrent.NewDefaultClientConfig()
	cfg.ListenPort = 0 // any free port, so a second torrent app doesn't block us
	cfg.DownloadRateLimiter = m.limiter
	cfg.Seed = true // sharing after finishing is decided per torrent by the share ratio
	// Every torrent brings its own storage (runTorrent), but without a default the library
	// opens one in the current folder and leaves a .torrent.bolt.db wherever the app started.
	cfg.DataDir = m.dataDir
	cfg.DefaultStorage = storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir:   m.settings.Dir,
		PieceCompletion: keepOpen{completion},
		FilePathMaker:   safeTorrentPath,
	})
	cfg.HTTPUserAgent = engine.UserAgent
	// Trackers and web seeds go through the proxy setting, read live so a change applies at
	// once. (The library can't proxy peer connections; Settings says so.)
	cfg.HTTPProxy = func(r *http.Request) (*url.URL, error) {
		fn, err := engine.ProxyFunc(m.Settings().Proxy)
		if err != nil || fn == nil {
			return nil, err
		}
		return fn(r)
	}
	cfg.Logger = cfg.Logger.WithFilterLevel(alog.Error)
	tc, err := torrent.NewClient(cfg)
	if err != nil {
		completion.Close()
		return nil, fmt.Errorf("torrent: %w", err)
	}
	m.tc, m.pc = tc, completion
	return tc, nil
}

// torrentDirLocked is the folder a torrent's files go in. It's decided once (download folder
// at that moment, plus a category subfolder when sorting is on) and remembered, so the torrent
// always continues where its data is, even after the download folder setting changes.
// Caller holds m.mu.
func (m *Manager) torrentDirLocked(it *Item, info *metainfo.Info) string {
	if it.Dir != "" {
		return it.Dir
	}
	dir := m.settings.Dir
	if m.settings.Categories && info != nil {
		if c := category(largestFile(info)); c != "" {
			dir = filepath.Join(dir, c)
		}
	}
	it.Dir = dir
	return dir
}

// prepareSparse creates each not-yet-existing torrent file (as the library's ".part" file)
// sparse, so unticked files and not-yet-downloaded parts don't take real disk space.
func prepareSparse(dir string, info *metainfo.Info) {
	files := info.UpvertedFiles()
	for i := range files {
		p := filepath.Join(dir, safeTorrentPath(storage.FilePathMakerOpts{Info: info, File: &files[i]}))
		if _, err := os.Lstat(p); err == nil {
			continue // already finished
		}
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := createSparse(p + ".part"); err != nil && !errors.Is(err, os.ErrExist) {
			log.Printf("sparse %s: %v", p, err)
		}
	}
}

func largestFile(info *metainfo.Info) string {
	if len(info.Files) == 0 {
		return info.BestName()
	}
	best := info.Files[0]
	for _, f := range info.Files {
		if f.Length > best.Length {
			best = f
		}
	}
	if p := best.BestPath(); len(p) > 0 {
		return p[len(p)-1]
	}
	return info.BestName()
}

// safeTorrentPath cleans every path part a torrent supplies, so a hostile torrent can't
// write outside the download folder or use names Windows can't store.
func safeTorrentPath(o storage.FilePathMakerOpts) string {
	parts := []string{engine.SafeName(o.Info.BestName())}
	for _, p := range o.File.BestPath() {
		parts = append(parts, engine.SafeName(p))
	}
	if len(o.Info.Files) == 0 { // single-file torrent: the name is the file
		return parts[0]
	}
	return filepath.Join(parts...)
}

func (m *Manager) runTorrent(ctx context.Context, it *Item) error {
	tc, err := m.torrentClient()
	if err != nil {
		return err
	}
	var spec *torrent.TorrentSpec
	if it.Torrent != nil {
		mi, err := metainfo.Load(bytes.NewReader(it.Torrent))
		if err != nil {
			return err
		}
		if spec, err = torrent.TorrentSpecFromMetaInfoErr(mi); err != nil {
			return err
		}
	} else if spec, err = torrent.TorrentSpecFromMagnetUri(it.URL); err != nil {
		return err
	}
	m.mu.Lock()
	pc := m.pc
	m.mu.Unlock()
	spec.Storage = storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir:   "", // unused: TorrentDirMaker picks the folder
		PieceCompletion: keepOpen{pc},
		FilePathMaker:   safeTorrentPath,
		// Called when the torrent's file list is known, before its files are opened.
		TorrentDirMaker: func(_ string, info *metainfo.Info, _ metainfo.Hash) string {
			m.mu.Lock()
			dir := m.torrentDirLocked(it, info)
			m.mu.Unlock()
			prepareSparse(dir, info)
			return dir
		},
	})
	t, _, err := tc.AddTorrentSpec(spec)
	if err != nil {
		return err
	}
	defer t.Drop() // pause = stop the torrent; finished pieces are remembered on disk

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.GotInfo():
	}
	info := t.Info()
	files := t.Files()
	m.mu.Lock()
	it.Name = engine.SafeName(info.BestName())
	it.Path = filepath.Join(m.torrentDirLocked(it, info), it.Name)
	if len(it.Files) != len(files) {
		it.Files = make([]TorrentFile, len(files))
		for i, f := range files {
			it.Files[i] = TorrentFile{Path: f.DisplayPath(), Size: f.Length()}
		}
	}
	m.saveLocked()
	m.mu.Unlock()

	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	appliedVer := -1
	var size, last int64
	var speed float64
	for {
		// Apply the ticked files: wanted ones download, unticked ones are left alone.
		m.mu.Lock()
		changed := it.filesVer != appliedVer
		if changed {
			appliedVer = it.filesVer
			skip := map[int]bool{}
			for _, i := range it.Skip {
				skip[i] = true
			}
			size = 0
			for i, f := range files {
				if skip[i] {
					f.SetPriority(torrent.PiecePriorityNone)
				} else {
					f.Download()
					size += f.Length()
				}
			}
			it.Size = size
			last = selectedDone(files, skip)
		}
		skip, dir := it.Skip, it.Dir
		m.mu.Unlock()

		if changed {
			if free, err := engine.FreeSpace(dir); err == nil && free < size-last+50<<20 {
				return fmt.Errorf("%w: this torrent needs %s more but only %s is free",
					engine.ErrNoSpace, engine.Human(size-last), engine.Human(free))
			}
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		skipSet := map[int]bool{}
		for _, i := range skip {
			skipSet[i] = true
		}
		done := selectedDone(files, skipSet)
		speed = 0.7*speed + 0.3*float64(done-last)
		last = done
		m.progress(it, done, size, int64(speed))
		if done >= size {
			m.mu.Lock()
			path := it.Path
			m.mu.Unlock()
			if err := m.afterDownload(ctx, it, path); err != nil {
				return err
			}
			return m.share(ctx, it, t, size)
		}
	}
}

// share keeps a finished torrent uploading to others until it has given back SeedRatio
// times its size (0 = stop right away). The download already counts as finished: it gets
// its notification and frees its slot in the queue while it shares.
func (m *Manager) share(ctx context.Context, it *Item, t *torrent.Torrent, size int64) error {
	m.mu.Lock()
	ratio := m.settings.SeedRatio
	if ratio <= 0 || size <= 0 {
		m.mu.Unlock()
		return nil
	}
	it.Status, it.Done, it.Speed, it.Error = Seeding, size, 0, ""
	if m.OnFinished != nil {
		go m.OnFinished(*it)
	}
	m.saveLocked()
	m.schedule() // its download slot is free now
	m.mu.Unlock()

	st := t.Stats()
	start := st.BytesWrittenData.Int64()
	last := start
	var speed float64
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		st := t.Stats()
		up := st.BytesWrittenData.Int64()
		speed = 0.7*speed + 0.3*float64(up-last)
		last = up
		m.mu.Lock()
		it.Uploaded, it.Speed = up-start, int64(speed)
		m.mu.Unlock()
		if float64(up-start) >= ratio*float64(size) {
			return nil
		}
	}
}

func selectedDone(files []*torrent.File, skip map[int]bool) int64 {
	var n int64
	for i, f := range files {
		if !skip[i] {
			n += f.BytesCompleted()
		}
	}
	return n
}

// SetTorrentFiles chooses which files of a torrent to download; skip lists the unticked ones.
func (m *Manager) SetTorrentFiles(id string, skip []int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	it := m.find(id)
	if it == nil {
		return ErrNotFound
	}
	if it.Kind != KindTorrent || len(it.Files) == 0 {
		return errors.New("file list isn't known yet")
	}
	seen := map[int]bool{}
	for _, i := range skip {
		if i < 0 || i >= len(it.Files) || seen[i] {
			return errors.New("bad file number")
		}
		seen[i] = true
	}
	if len(seen) == len(it.Files) {
		return errors.New("tick at least one file")
	}
	newlyTicked := false
	for _, i := range it.Skip {
		if !seen[i] {
			newlyTicked = true
		}
	}
	it.Skip = append([]int(nil), skip...)
	it.filesVer++
	if it.Status == Done && newlyTicked {
		it.Status = Queued // finished, but now there are more files to get
	}
	m.saveLocked()
	m.schedule()
	return nil
}

// Close stops all downloads (they resume on next start) and saves everything.
func (m *Manager) Close() {
	m.mu.Lock()
	if !m.closed {
		close(m.stop)
	}
	m.closed = true
	for _, it := range m.items {
		if it.cancel != nil {
			it.cancel() // status stays Running, so it's queued again next start
		}
	}
	m.mu.Unlock()
	m.wg.Wait()

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if it.Status == Running {
			it.Status = Queued
		}
		if it.Status == Seeding {
			it.Status = Done // sharing stops when the app closes; it doesn't restart by itself
		}
	}
	m.saveLocked()
	if m.tc != nil {
		m.tc.Close()
	}
	if m.pc != nil {
		m.pc.Close()
	}
}
