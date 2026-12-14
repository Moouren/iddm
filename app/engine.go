package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Settings struct {
	Dir              string `json:"dir"`
	MaxConcurrent    int    `json:"maxConcurrent"`
	Connections      int    `json:"connections"`
	SpeedLimitKB     int    `json:"speedLimitKB"`
	OpenOnAdd        bool   `json:"openOnAdd"`
	StartWithWindows bool   `json:"startWithWindows"`
	YtdlpQuality     string `json:"ytdlpQuality"`
	ResumeOnStart    bool   `json:"resumeOnStart"` // continue unfinished downloads when IDDM starts
}

func defaultSettings() Settings {
	return Settings{
		Dir:           filepath.Join(downloadsDir(), "IDDM"),
		MaxConcurrent: 3,
		Connections:   8,
		OpenOnAdd:     true,
		YtdlpQuality:  "best",
		ResumeOnStart: true,
	}
}

// Segment is one byte range of a multi-connection download. End is exclusive.
type Segment struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Pos   int64 `json:"pos"`
	// Synced: up to here the data is known to be on disk (flushed). After a
	// crash or power cut, downloading continues from here, never from Pos.
	Synced int64 `json:"synced"`
}

type Item struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"` // file | hls | ytdlp
	URL      string            `json:"url"`
	Variant  string            `json:"variant,omitempty"` // HLS quality playlist
	Quality  string            `json:"quality,omitempty"` // yt-dlp quality
	Title    string            `json:"title,omitempty"`
	Name     string            `json:"name"`
	Dir      string            `json:"dir"`
	Path     string            `json:"path,omitempty"` // final file once complete
	Size     int64             `json:"size"`           // -1 = unknown
	Done     int64             `json:"done"`
	Status   string            `json:"status"` // queued downloading paused completed failed
	Phase    string            `json:"phase,omitempty"`
	Error    string            `json:"error,omitempty"`
	Resume   bool              `json:"resumable"`
	Segments []*Segment        `json:"segments,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Parts    int               `json:"parts,omitempty"` // HLS segments
	PartsOK  int               `json:"partsDone,omitempty"`
	Added    time.Time         `json:"added"`
	Finished time.Time         `json:"finished,omitempty"`
	Speed    float64           `json:"speed"`
	Conns    int               `json:"conns"`
	Extra    bool              `json:"extraQueued,omitempty"` // HLS: separate audio already queued
	OrigName string            `json:"origName,omitempty"`    // the server's name for the file (to recognise it again)
	Waiting  bool              `json:"waiting,omitempty"`     // connection lost: reconnecting by itself
	// Page is the web page the download was started from (where the link or
	// "Download video" was clicked). When the link expires, IDDM reopens it so
	// the user can click again and the download continues with the new link.
	Page         string `json:"page,omitempty"`
	AwaitingLink bool   `json:"awaitingLink,omitempty"` // page reopened: the next download clicked there continues this one

	lastDone    int64
	started     time.Time // when the current run began (for the log)
	startAt     int64     // bytes already done when it began
	lastTryDone int64     // progress when the last reconnect attempt began
	reset       bool      // restart requested while the old run was still stopping
	removed     bool      // deleted while running: clean up once the run has stopped
}

type AddRequest struct {
	URL       string   `json:"url"`
	URLs      []string `json:"urls"`
	Kind      string   `json:"kind"`
	Variant   string   `json:"variant"`
	Quality   string   `json:"quality"`
	Name      string   `json:"name"`
	Dir       string   `json:"dir"`
	Title     string   `json:"title"`
	Referer   string   `json:"referer"`
	Page      string   `json:"page"` // the web page it was clicked on
	Cookie    string   `json:"cookie"`
	UserAgent string   `json:"userAgent"`
	Paused    bool     `json:"paused"`
	Source    string   `json:"-"` // window | sourceExtension

}

type Engine struct {
	mu       sync.Mutex
	items    []*Item
	running  map[string]context.CancelFunc // includes runs that are still stopping
	settings Settings
	limiter  *RateLimiter
	changed  chan struct{}
	dirty    bool
	tools    ToolsState
	uiOpen   func() int               // number of open app windows (set by the server)
	wake     map[string]chan struct{} // downloads waiting to reconnect: "Resume" retries now
	closing  bool                     // shutting down: start nothing new

	awaiting   string    // download waiting for a new link from its page
	awaitUntil time.Time // ... until then
}

type ToolsState struct {
	Installing bool   `json:"installing"`
	Message    string `json:"message,omitempty"`
	Ytdlp      string `json:"ytdlp,omitempty"`
	Ready      bool   `json:"ready"`
}

func NewEngine() *Engine {
	e := &Engine{running: map[string]context.CancelFunc{}, changed: make(chan struct{}, 1), wake: map[string]chan struct{}{}}
	e.settings = defaultSettings()
	readJSON(filepath.Join(homeDir(), "settings.json"), &e.settings)
	readJSON(filepath.Join(homeDir(), "downloads.json"), &e.items)
	interrupted := 0
	for _, it := range e.items {
		if it.Status == "downloading" || it.Status == "queued" {
			interrupted++ // IDDM was closed, crashed, or the PC was shut down while these ran
			it.Status = "paused"
			if e.settings.ResumeOnStart {
				it.Status = "queued"
			}
		}
		trustSynced(it)
		it.Speed, it.Conns, it.Phase, it.Waiting, it.AwaitingLink = 0, 0, "", false, false
		it.lastDone = it.Done
	}
	log.Printf("download list: %d entries, %d were interrupted (continue automatically: %v)", len(e.items), interrupted, e.settings.ResumeOnStart)
	e.limiter = NewRateLimiter(e.settings.SpeedLimitKB)
	e.tools.Ready = len(missingTools()) == 0
	go e.saver()
	go e.sampler()
	return e
}

func readJSON(path string, v any) {
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, v); err != nil {
			log.Println("read", path, err)
		}
	}
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// touch marks state as changed: it will be saved and pushed to open windows.
func (e *Engine) touch() {
	e.dirty = true
	select {
	case e.changed <- struct{}{}:
	default:
	}
}

func (e *Engine) saver() {
	for range time.Tick(2 * time.Second) {
		e.save()
	}
}

func (e *Engine) save() {
	e.mu.Lock()
	if !e.dirty {
		e.mu.Unlock()
		return
	}
	e.dirty = false
	data, err := json.MarshalIndent(e.items, "", " ")
	e.mu.Unlock()
	if err == nil {
		tmp := filepath.Join(homeDir(), "downloads.json.tmp")
		err = os.WriteFile(tmp, data, 0o600)
		if err == nil {
			err = os.Rename(tmp, filepath.Join(homeDir(), "downloads.json"))
		}
		if err != nil {
			log.Println("saving the download list:", err)
		}
	}
}

// sampler computes download speeds once a second.
func (e *Engine) sampler() {
	for range time.Tick(time.Second) {
		e.mu.Lock()
		active := false
		for _, it := range e.items {
			if it.Status != "downloading" {
				continue
			}
			active = true
			if it.Kind == "ytdlp" {
				continue // yt-dlp reports its own speed
			}
			inst := float64(it.Done - it.lastDone)
			if inst < 0 {
				inst = 0
			}
			it.Speed = it.Speed*0.5 + inst*0.5
			it.lastDone = it.Done
		}
		if active {
			e.touch()
		}
		e.mu.Unlock()
	}
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Snapshot is what the window and the extension see. Cookies are never sent out.
type Snapshot struct {
	Items    []Item     `json:"items"`
	Settings Settings   `json:"settings"`
	Tools    ToolsState `json:"tools"`
	Version  string     `json:"version"`
	Crash    string     `json:"lastCrash,omitempty"` // the previous run crashed; report file name
}

func (e *Engine) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]Item, len(e.items))
	for i, it := range e.items {
		c := *it
		c.Headers = nil
		if len(c.Segments) > 64 {
			c.Segments = c.Segments[:64]
		}
		segs := make([]*Segment, len(c.Segments))
		for j, s := range c.Segments {
			cp := *s
			segs[j] = &cp
		}
		c.Segments = segs
		out[i] = c
	}
	return Snapshot{Items: out, Settings: e.settings, Tools: e.tools, Version: Version, Crash: takeLastCrash()}
}

func (e *Engine) Add(r AddRequest) ([]*Item, error) {
	if !isWebURL(r.Page) {
		r.Page = ""
	}
	if r.Source == sourceExtension {
		r.Dir = "" // the browser never chooses folders; downloads go to the folder from Settings
	}
	dir, err := cleanDir(r.Dir)
	if err != nil {
		return nil, err
	}
	r.Dir = dir
	if r.URL != "" && len(r.URLs) == 0 && r.Source == sourceExtension {
		if it := e.continueAwaiting(r); it != nil {
			return []*Item{it}, nil
		}
	}
	urls := r.URLs
	if r.URL != "" {
		urls = append([]string{r.URL}, urls...)
	}
	if len(urls) == 0 {
		return nil, errors.New("no link given")
	}
	e.mu.Lock()
	var added []*Item
	for _, u := range urls {
		u = strings.TrimSpace(u)
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			continue
		}
		kind := kindFor(r.Kind, u)
		dup := false
		for _, it := range e.items {
			if it.URL == u && it.Variant == r.Variant && it.Kind == kind && it.Status != "completed" {
				dup = true
				added = append(added, it)
				if it.Status == "failed" || it.Status == "paused" {
					// Added again: continue it, with the browser's fresh cookies.
					for k, v := range map[string]string{"Referer": r.Referer, "Cookie": r.Cookie, "User-Agent": r.UserAgent} {
						if v != "" {
							it.Headers[k] = v
						}
					}
					if r.Page != "" {
						it.Page = r.Page
					}
					it.Status, it.Error = "queued", ""
					log.Printf("[%s] added again: continuing it", short(it.ID))
				}
			}
		}
		if dup {
			continue
		}
		it := &Item{
			ID: newID(), Kind: kind, URL: u, Variant: r.Variant, Quality: r.Quality, Title: r.Title,
			Name: sanitizeName(r.Name), Dir: r.Dir, Size: -1, Status: "queued", Added: time.Now(),
			Headers: map[string]string{}, Page: r.Page,
		}
		if it.Dir == "" {
			it.Dir = e.settings.Dir
		}
		if kind == "ytdlp" && it.Quality == "" {
			it.Quality = e.settings.YtdlpQuality
		}
		if r.Paused {
			it.Status = "paused"
		}
		for k, v := range map[string]string{"Referer": r.Referer, "Cookie": r.Cookie, "User-Agent": r.UserAgent} {
			if v != "" {
				it.Headers[k] = v
			}
		}
		e.items = append(e.items, it)
		added = append(added, it)
		log.Printf("[%s] added %s from %s: %s (page %s, cookies=%v referer=%v paused=%v)", short(it.ID), kind, orUnknown(r.Source),
			safeURL(u), orUnknown(safeURL(r.Page)), r.Cookie != "", r.Referer != "", r.Paused)
	}
	e.touch()
	e.mu.Unlock()
	if len(added) == 0 {
		return nil, errors.New("only http(s) links can be downloaded")
	}
	e.Pump()
	return added, nil
}

// kindFor decides how a link is downloaded when the sender did not say.
func kindFor(kind, u string) string {
	if kind != "" {
		return kind
	}
	switch {
	case isYtdlpSite(u):
		return "ytdlp"
	case strings.Contains(strings.ToLower(strings.SplitN(u, "?", 2)[0]), ".m3u8"):
		return "hls"
	}
	return "file"
}

// cleanDir accepts only a full folder path (like C:\Users\you\Downloads), so
// a download can never end up somewhere relative to wherever IDDM runs from.
func cleanDir(d string) (string, error) {
	d = strings.TrimSpace(d)
	if d == "" {
		return "", nil
	}
	if !filepath.IsAbs(d) {
		return "", errors.New("the folder must be a full path, for example " + exampleDir)
	}
	return filepath.Clean(d), nil
}

// sourceExtension marks downloads handed over by the browser extension.
const sourceExtension = "browser extension"

func isWebURL(u string) bool {
	l := strings.ToLower(u)
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

func isYtdlpSite(u string) bool {
	l := strings.ToLower(u)
	for _, h := range []string{"youtube.com/", "youtu.be/", "youtube-nocookie.com/"} {
		if strings.Contains(l, h) {
			return true
		}
	}
	return false
}

func (e *Engine) find(id string) *Item {
	for _, it := range e.items {
		if it.ID == id {
			return it
		}
	}
	return nil
}

// Pump starts queued downloads while there are free slots.
func (e *Engine) Pump() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closing {
		return
	}
	for len(e.running) < e.settings.MaxConcurrent {
		var next *Item
		for _, it := range e.items {
			if it.Status == "queued" && e.running[it.ID] == nil {
				next = it
				break
			}
		}
		if next == nil {
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		e.running[next.ID] = cancel
		next.Status, next.Error, next.Phase = "downloading", "", ""
		next.lastDone = next.Done
		next.started, next.startAt = time.Now(), next.Done
		if next.Name == "" {
			log.Printf("[%s] start %s (new)", short(next.ID), next.Kind)
		} else {
			log.Printf("[%s] start %s %q (%s done)", short(next.ID), next.Kind, next.Name, fmtBytes(next.Done))
		}
		e.touch()
		go e.run(ctx, next)
	}
}

func (e *Engine) run(ctx context.Context, it *Item) {
	err := e.withRetries(ctx, it, func() (err error) {
		// A bug in one download must not take the whole app down.
		defer recoverRun("download "+short(it.ID), func(msg string) {
			err = errors.New("internal error in IDDM (" + msg + "). Details are in the log; please report it")
		})
		switch it.Kind {
		case "hls":
			return e.runHLS(ctx, it)
		case "ytdlp":
			return e.runYtdlp(ctx, it)
		default:
			return e.runFile(ctx, it)
		}
	})
	e.mu.Lock()
	delete(e.running, it.ID)
	it.Speed, it.Conns = 0, 0
	elapsed := time.Since(it.started)
	took := elapsed.Round(100 * time.Millisecond)
	got := it.Done - it.startAt
	switch {
	case it.removed:
		log.Printf("[%s] deleted while running (after %s)", short(it.ID), took)
		go removePartial(it)
	case it.reset:
		log.Printf("[%s] restarting from the beginning", short(it.ID))
		resetItem(it)
	case ctx.Err() != nil:
		log.Printf("[%s] stopped: %s (%s this run, %s)", short(it.ID), it.Status, fmtBytes(got), took)
	case err != nil:
		it.Status, it.Error, it.Phase = "failed", err.Error(), ""
		log.Printf("[%s] FAILED after %s (%s this run): %v\n      %s", short(it.ID), took, fmtBytes(got), err, safeURL(it.URL))
	default:
		it.Status, it.Phase, it.Finished = "completed", "", time.Now()
		speed := ""
		if secs := elapsed.Seconds(); secs > 0 && got > 0 {
			speed = ", " + fmtBytes(int64(float64(got)/secs)) + "/s"
		}
		log.Printf("[%s] completed %q: %s in %s%s -> %s", short(it.ID), it.Name, fmtBytes(it.Size), took, speed, it.Path)
	}
	e.touch()
	e.mu.Unlock()
	e.Pump()
}

func (e *Engine) Action(id, action string) error {
	e.mu.Lock()
	it := e.find(id)
	if it == nil {
		e.mu.Unlock()
		return errors.New("download not found")
	}
	if action != "open" && action != "folder" {
		log.Printf("[%s] user: %s (was %s)", short(id), action, it.Status)
	}
	switch action {
	case "pause":
		if it.Status == "downloading" || it.Status == "queued" {
			it.Status, it.Phase = "paused", ""
			if cancel := e.running[id]; cancel != nil {
				cancel()
			}
		}
	case "resume":
		if it.Status == "paused" || it.Status == "failed" {
			it.Status, it.Error = "queued", ""
		} else if w := e.wake[id]; w != nil {
			select { // waiting to reconnect: try now
			case w <- struct{}{}:
			default:
			}
		}
	case "restart":
		if cancel := e.running[id]; cancel != nil {
			cancel()
			it.reset = true // the stopping run cleans up, then it starts again
		} else {
			resetItem(it)
		}
		it.Status, it.Error, it.Phase = "queued", "", ""
	case "delete":
		if cancel := e.running[id]; cancel != nil {
			cancel()
			it.removed = true
		} else if it.Status != "completed" {
			go removePartial(it)
		}
		for i, x := range e.items {
			if x == it {
				e.items = append(e.items[:i], e.items[i+1:]...)
				break
			}
		}
	case "getlink":
		// Reopen the page so the user can click the download again; the next
		// download from the browser then continues this one (see continueAwaiting).
		if it.Page == "" {
			e.mu.Unlock()
			return errors.New("IDDM does not know which page this download came from (it was added by hand or with an older version). Paste a new address instead")
		}
		if it.Status == "completed" || it.Kind == "ytdlp" {
			e.mu.Unlock()
			return errors.New("this download does not need a new link")
		}
		e.awaitLink(it)
		page := it.Page
		e.touch()
		e.mu.Unlock()
		return openBrowser(page)
	case "cancelgetlink":
		if e.awaiting == id {
			e.awaiting = ""
		}
		it.AwaitingLink = false
	case "openpage":
		e.mu.Unlock()
		if !isWebURL(it.Page) {
			return errors.New("IDDM does not know which page this download came from")
		}
		return openBrowser(it.Page)
	case "open":
		e.mu.Unlock()
		if it.Path == "" {
			return errors.New("the file is not finished yet")
		}
		if _, err := os.Stat(it.Path); err != nil {
			return errors.New("the file was moved or deleted")
		}
		return openPath(it.Path)
	case "folder":
		e.mu.Unlock()
		p := it.Path
		if p == "" {
			p = filepath.Join(it.Dir, it.Name)
		}
		return showPath(p)
	case "up", "down":
		for i, x := range e.items {
			if x == it {
				j := i - 1
				if action == "down" {
					j = i + 1
				}
				if j >= 0 && j < len(e.items) {
					e.items[i], e.items[j] = e.items[j], e.items[i]
				}
				break
			}
		}
	default:
		e.mu.Unlock()
		return errors.New("unknown action")
	}
	e.touch()
	e.mu.Unlock()
	e.Pump()
	return nil
}

func (e *Engine) Bulk(action string) {
	log.Printf("user: %s", action)
	e.mu.Lock()
	switch action {
	case "pauseAll":
		for _, it := range e.items {
			if it.Status == "downloading" || it.Status == "queued" {
				it.Status = "paused"
				if cancel := e.running[it.ID]; cancel != nil {
					cancel()
				}
			}
		}
	case "resumeAll":
		for _, it := range e.items {
			if it.Status == "paused" {
				it.Status = "queued"
			}
		}
	case "clearCompleted":
		kept := e.items[:0]
		for _, it := range e.items {
			if it.Status != "completed" {
				kept = append(kept, it)
			}
		}
		e.items = kept
	}
	e.touch()
	e.mu.Unlock()
	e.Pump()
}

func (e *Engine) SetSettings(s Settings) error {
	if s.MaxConcurrent < 1 {
		s.MaxConcurrent = 1
	}
	if s.MaxConcurrent > 20 {
		s.MaxConcurrent = 20
	}
	if s.Connections < 1 {
		s.Connections = 1
	}
	if s.Connections > 32 {
		s.Connections = 32
	}
	if s.SpeedLimitKB < 0 {
		s.SpeedLimitKB = 0
	}
	dir, err := cleanDir(s.Dir)
	if err != nil {
		return err
	}
	s.Dir = dir
	if s.Dir == "" {
		s.Dir = defaultSettings().Dir
	}
	if s.YtdlpQuality == "" {
		s.YtdlpQuality = "best"
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return errors.New("cannot use that folder: " + err.Error())
	}
	e.mu.Lock()
	old := e.settings
	e.settings = s
	e.limiter.SetLimit(s.SpeedLimitKB)
	e.touch()
	e.mu.Unlock()
	if old.StartWithWindows != s.StartWithWindows {
		setAutostart(s.StartWithWindows)
	}
	logSettings(s)
	if err := writeJSON(filepath.Join(homeDir(), "settings.json"), s); err != nil {
		log.Println("saving settings:", err)
	}
	e.Pump()
	return nil
}

// Shutdown pauses running downloads (keeping their progress) and saves.
func (e *Engine) Shutdown() {
	e.mu.Lock()
	e.closing = true
	log.Printf("shutting down: stopping %d running download(s)", len(e.running))
	for id, cancel := range e.running {
		cancel()
		if it := e.find(id); it != nil {
			// "queued", not "paused": with "continue when IDDM starts" on,
			// they go on by themselves next time.
			it.Status = "queued"
		}
	}
	e.touch()
	e.mu.Unlock()
	// Let the downloads flush their data to disk and record their positions.
	for i := 0; i < 50; i++ {
		e.mu.Lock()
		n := len(e.running)
		e.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.save()
}

func (e *Engine) setPhase(it *Item, phase string) {
	e.mu.Lock()
	it.Phase = phase
	e.touch()
	e.mu.Unlock()
}

// uniquePath returns dir/name, or "name (2).ext" etc. if that already exists
// or is reserved by another download in the list.
func (e *Engine) uniquePath(dir, name string, self *Item) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	taken := func(p string) bool {
		if _, err := os.Stat(p); err == nil {
			return true
		}
		for _, it := range e.items {
			if it != self && it.Status != "completed" && strings.EqualFold(filepath.Join(it.Dir, it.Name), p) {
				return true
			}
		}
		return false
	}
	p := filepath.Join(dir, name)
	for i := 2; taken(p); i++ {
		p = filepath.Join(dir, stem+" ("+strconv.Itoa(i)+")"+ext)
	}
	return p
}

// resetItem forgets all progress (call with e.mu held, never while it runs).
func resetItem(it *Item) {
	removePartial(it)
	it.Segments, it.Done, it.Size, it.PartsOK, it.Path, it.Extra = nil, 0, -1, 0, "", false
	it.reset = false
}

// settingsCopy reads the settings safely from download goroutines.
func (e *Engine) settingsCopy() Settings {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings
}

func removePartial(it *Item) {
	if it.Name == "" {
		return
	}
	base := filepath.Join(it.Dir, it.Name)
	os.Remove(base + ".iddm")
	os.RemoveAll(base + ".iddm-parts")
	if it.Kind == "ytdlp" {
		cleanupYtdlpPartials(it.Dir, it.Name)
	}
}

func sanitizeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, ". ")
	if len(s) > 180 {
		s = s[:180]
	}
	return s
}

var extRe = regexp.MustCompile(`\.[A-Za-z0-9]{1,5}$`)

// stripExt removes a real-looking extension ("clip.mp4" -> "clip") but keeps
// dots that are part of a title ("Episode 1.5 final").
func stripExt(name string) string {
	if m := extRe.FindString(name); strings.ContainsAny(strings.ToLower(m), "abcdefghijklmnopqrstuvwxyz") {
		return strings.TrimSuffix(name, m)
	}
	return name
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
