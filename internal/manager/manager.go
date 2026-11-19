// Package manager keeps the download list: queueing, pause/resume, persistence, torrents.
package manager

import (
	"bytes"
	"context"
	"crypto/rand"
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
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Ayedeal28/CepatSikitLah/internal/engine"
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
)

const (
	KindHTTP    = "http"
	KindTorrent = "torrent"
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

	header   http.Header // Cookie/Referer from the browser: kept in memory only, never written to disk
	cancel   context.CancelFunc
	done     chan struct{} // closed when the running download has fully stopped
	filesVer int           // bumped when Skip changes, so a running torrent re-applies it
}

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
}

func (s *Settings) validate() error {
	if s.Connections < 1 || s.Connections > 32 {
		return errors.New("connections must be 1 to 32")
	}
	if s.MaxActive < 1 || s.MaxActive > 10 {
		return errors.New("downloads at once must be 1 to 10")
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
	if f < t {
		return cur >= f && cur < t
	}
	return cur >= f || cur < t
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
	tc       *torrent.Client // started on first torrent
	tcDir    string          // folder tc was started with
	limiter  *rate.Limiter   // shared by every download, HTTP and torrent
	wg       sync.WaitGroup
	closed   bool
	stop     chan struct{} // ends the schedule watcher
	now      func() time.Time
}

// New loads the list and settings from dataDir and resumes unfinished downloads.
func New(dataDir string) (*Manager, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	m := &Manager{
		dataDir:  dataDir,
		client:   engine.NewClient(),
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
	for _, it := range m.items {
		if it.Status == Running {
			it.Status = Queued // was running when the app closed: pick it up again
		}
		it.Speed = 0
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
		it.Torrent = nil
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
	if err := s.validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settings = s
	m.applyLimitLocked()
	m.checkScheduleLocked()
	return writeJSON(filepath.Join(m.dataDir, "settings.json"), s)
}

// Add queues a link: http(s) or magnet. header may carry Cookie and Referer.
func (m *Manager) Add(link string, header http.Header) (Item, error) {
	link = strings.TrimSpace(link)
	if len(link) > 8192 {
		return Item{}, errors.New("link is too long")
	}
	if m.hasActive(link) {
		return Item{}, ErrDuplicate
	}
	it := &Item{ID: newID(), URL: link, Status: Queued, Added: time.Now(), Size: -1, header: header}
	switch {
	case strings.HasPrefix(link, "magnet:"):
		if _, err := metainfo.ParseMagnetUri(link); err != nil {
			return Item{}, fmt.Errorf("bad magnet link: %w", err)
		}
		it.Kind, it.Name = KindTorrent, "magnet link (getting info...)"
	default:
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Item{}, errors.New("only http, https and magnet links are supported")
		}
		it.Kind, it.Name = KindHTTP, engine.SafeName(filepath.Base(u.Path))
		if strings.HasSuffix(strings.ToLower(u.Path), ".torrent") {
			data, err := m.fetchTorrentFile(link, header)
			if err != nil {
				return Item{}, err
			}
			return m.AddTorrentFile(data)
		}
	}
	return m.insert(it), nil
}

// AddTorrentFile queues the contents of a .torrent file.
func (m *Manager) AddTorrentFile(data []byte) (Item, error) {
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return Item{}, fmt.Errorf("not a valid .torrent file: %w", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		return Item{}, fmt.Errorf("not a valid .torrent file: %w", err)
	}
	it := &Item{ID: newID(), Kind: KindTorrent, Torrent: data, Name: engine.SafeName(info.BestName()),
		Size: info.TotalLength(), Status: Queued, Added: time.Now()}
	return m.insert(it), nil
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
	resp, err := m.client.Do(req)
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

func (m *Manager) insert(it *Item) Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = append(m.items, it)
	m.saveLocked()
	m.schedule()
	return *it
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
	if it.Status == Paused || it.Status == Failed {
		it.Status, it.Error = Queued, ""
		m.saveLocked()
		m.schedule()
	}
	return nil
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
	if !m.insideDownloads(it.Path) {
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

func (m *Manager) insideDownloads(p string) bool {
	dir := m.Settings().Dir
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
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
	for _, it := range m.items {
		if active >= m.settings.MaxActive {
			return
		}
		if it.Status == Queued {
			ctx, cancel := context.WithCancel(context.Background())
			it.Status, it.Error, it.cancel, it.done = Running, "", cancel, make(chan struct{})
			active++
			m.wg.Add(1)
			go m.run(ctx, it)
		}
	}
}

func (m *Manager) run(ctx context.Context, it *Item) {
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
		if it.Kind == KindTorrent {
			err = m.runTorrent(ctx, it)
		} else {
			err = m.runHTTP(ctx, it)
		}
	}()

	m.mu.Lock()
	defer m.mu.Unlock()
	defer close(it.done)
	it.cancel, it.Speed = nil, 0
	switch {
	case ctx.Err() != nil:
		// Paused, removed or app closing: whoever cancelled already set the status.
	case err != nil:
		log.Printf("download %s (%s) failed: %v", it.ID, it.URL, err)
		it.Status, it.Error = Failed, friendly(err)
	default:
		it.Status, it.Done = Done, max(it.Size, it.Done)
	}
	m.saveLocked()
	m.schedule()
}

// friendly turns network errors into something a non-programmer understands.
// The full error still goes to app.log.
func friendly(err error) string {
	var dns *net.DNSError
	var nerr net.Error
	var uerr *url.Error
	switch {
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
	case errors.Is(err, engine.ErrNoSpace), errors.Is(err, engine.ErrWebPage), errors.Is(err, engine.ErrInsecureRedirect):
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
	m.mu.Lock()
	path, header, conns, dir := it.Path, it.header, m.settings.Connections, m.settings.Dir
	m.mu.Unlock()

	// The folder may have been deleted or be on a drive that was unplugged since it was chosen.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("can't use the download folder %s: %w", dir, err)
	}
	if path == "" {
		info, err := engine.Probe(ctx, m.client, it.URL, header)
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
	final, err := engine.Download(ctx, m.client, engine.Options{
		URL: it.URL, Path: path, Connections: conns, Header: header, Limiter: m.limiter,
		OnProgress: func(done, size, speed int64) { m.progress(it, done, size, speed) },
	})
	if err == nil && final != path {
		m.mu.Lock()
		it.Path, it.Name = final, filepath.Base(final)
		m.mu.Unlock()
	}
	return err
}

var ErrDuplicate = errors.New("this link is already in your list")

// Check makes sure a link is a downloadable file before the browser hands it over, so the
// browser's own download is only cancelled when the app can really take it.
func (m *Manager) Check(ctx context.Context, link string, header http.Header) error {
	if m.hasActive(link) {
		return ErrDuplicate
	}
	if strings.HasPrefix(link, "magnet:") {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	info, err := engine.Probe(ctx, m.client, link, header)
	if err != nil {
		return errors.New(friendly(err))
	}
	if info.WebPage && !strings.HasSuffix(strings.ToLower(link), ".torrent") {
		return engine.ErrWebPage
	}
	return nil
}

// hasActive reports whether link is in the list and not finished.
func (m *Manager) hasActive(link string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range m.items {
		if it.URL == link && it.Status != Done {
			return true
		}
	}
	return false
}

// freePathLocked picks a file name in the download folder that neither an existing file
// nor another download is using, so nothing gets overwritten. Caller holds m.mu.
func (m *Manager) freePathLocked(name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; ; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		p := filepath.Join(m.settings.Dir, n)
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

func (m *Manager) torrentClient() (*torrent.Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tc != nil {
		// Never restart a live client: running torrents would hang. A new download folder
		// applies to torrents after the app restarts.
		// shortcut: per-torrent storage dirs would apply it at once; do that if users ask.
		return m.tc, nil
	}
	completion, err := storage.NewBoltPieceCompletion(m.dataDir)
	if err != nil {
		return nil, fmt.Errorf("torrent: %w", err)
	}
	cfg := torrent.NewDefaultClientConfig()
	cfg.ListenPort = 0 // any free port, so a second torrent app doesn't block us
	cfg.DownloadRateLimiter = m.limiter
	cfg.DefaultStorage = storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir:   m.settings.Dir,
		PieceCompletion: completion,
		FilePathMaker:   safeTorrentPath,
	})
	cfg.Logger = cfg.Logger.WithFilterLevel(alog.Error)
	tc, err := torrent.NewClient(cfg)
	if err != nil {
		completion.Close()
		return nil, fmt.Errorf("torrent: %w", err)
	}
	m.tc, m.tcDir = tc, m.settings.Dir
	return tc, nil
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
	var t *torrent.Torrent
	if it.Torrent != nil {
		mi, err := metainfo.Load(bytes.NewReader(it.Torrent))
		if err != nil {
			return err
		}
		t, err = tc.AddTorrent(mi)
		if err != nil {
			return err
		}
	} else if t, err = tc.AddMagnet(it.URL); err != nil {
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
	it.Path = filepath.Join(m.tcDir, it.Name) // where the torrent client really writes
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
		skip, dir := it.Skip, m.tcDir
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
	}
	m.saveLocked()
	if m.tc != nil {
		m.tc.Close()
	}
}
